package dockerapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/local/paths"
	"golang.org/x/sys/unix"
)

const (
	logKeyError      = "error"
	logKeySocketPath = "socket_path"
)

// Options configures an [Endpoint].
type Options struct {
	// AcquireActivity runs before dispatch. A nil release refuses this connection.
	//exhaustruct:optional
	AcquireActivity func(string) func()
	SocketPath      string
	Dial            func(context.Context) (net.Conn, error)
	Logger          *slog.Logger
}

// Endpoint owns a local Docker API listener.
type Endpoint struct {
	acquireActivity func(string) func()
	socketPath      string
	socketID        socketIdentity
	dial            func(context.Context) (net.Conn, error)
	logger          *slog.Logger
	listener        *net.UnixListener

	mu          sync.Mutex
	connections map[*connection]struct{}
	serveCalled bool
	closed      bool
	wg          sync.WaitGroup
	closeOnce   sync.Once
	closeErr    error
}

type connection struct {
	client  net.Conn
	backend net.Conn
}

type socketIdentity struct {
	device string
	inode  uint64
}

// New creates the local Docker API listener.
func New(options Options) (*Endpoint, error) {
	if options.SocketPath == "" {
		return nil, errors.New("docker API socket path is required")
	}

	if !filepath.IsAbs(options.SocketPath) {
		return nil, fmt.Errorf("docker API socket path must be absolute: %q", options.SocketPath)
	}

	if options.Dial == nil {
		return nil, errors.New("docker API backend dial function is required")
	}

	if err := paths.CheckSocketPath(options.SocketPath); err != nil {
		return nil, fmt.Errorf("check Docker API socket path %s: %w", options.SocketPath, err)
	}

	parent := filepath.Dir(options.SocketPath)
	if err := paths.EnsureRuntime(parent); err != nil {
		return nil, fmt.Errorf("prepare Docker API socket directory: %w", err)
	}

	if err := removeStaleSocket(options.SocketPath); err != nil {
		return nil, err
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: options.SocketPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen on Docker API socket %s: %w", options.SocketPath, err)
	}

	listener.SetUnlinkOnClose(false)

	cleanup := func() {
		_ = listener.Close()
		_ = removeSocket(options.SocketPath, socketIdentity{})
	}

	if err := os.Chmod(options.SocketPath, 0o600); err != nil {
		cleanup()

		return nil, fmt.Errorf("set Docker API socket %s mode: %w", options.SocketPath, err)
	}

	socketID, err := inspectSocket(options.SocketPath)
	if err != nil {
		cleanup()

		return nil, err
	}

	logger := options.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &Endpoint{
		acquireActivity: options.AcquireActivity,
		socketPath:      options.SocketPath,
		socketID:        socketID,
		dial:            options.Dial,
		logger:          logger,
		listener:        listener,
		mu:              sync.Mutex{},
		connections:     make(map[*connection]struct{}),
		serveCalled:     false,
		closed:          false,
		wg:              sync.WaitGroup{},
		closeOnce:       sync.Once{},
		closeErr:        nil,
	}, nil
}

// Serve accepts and relays Docker API connections until ctx ends or [Endpoint.Close] is called.
func (endpoint *Endpoint) Serve(ctx context.Context) error {
	endpoint.mu.Lock()
	if endpoint.serveCalled {
		endpoint.mu.Unlock()

		return errors.New("docker API endpoint Serve may be called only once")
	}

	if endpoint.closed {
		endpoint.mu.Unlock()

		return net.ErrClosed
	}

	endpoint.serveCalled = true
	endpoint.mu.Unlock()

	stop := context.AfterFunc(ctx, func() {
		if err := endpoint.Close(); err != nil {
			endpoint.logger.ErrorContext(
				context.WithoutCancel(ctx),
				"Close Docker API endpoint after context cancellation",
				logKeyError,
				err,
			)
		}
	})
	defer stop()
	defer func() {
		if err := endpoint.Close(); err != nil {
			endpoint.logger.ErrorContext(ctx, "Close Docker API endpoint after serving", logKeyError, err)
		}
	}()

	for {
		client, err := endpoint.listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("serve Docker API endpoint: %w", ctx.Err())
			}

			endpoint.mu.Lock()
			closed := endpoint.closed
			endpoint.mu.Unlock()

			if closed || errors.Is(err, net.ErrClosed) {
				return nil
			}

			return fmt.Errorf("accept Docker API connection on %s: %w", endpoint.socketPath, err)
		}

		if !endpoint.startConnection(ctx, client) {
			_ = client.Close()

			return nil
		}
	}
}

// Close stops the listener, closes every active connection, and removes the socket.
func (endpoint *Endpoint) Close() error {
	endpoint.closeOnce.Do(func() {
		endpoint.mu.Lock()
		endpoint.closed = true
		listener := endpoint.listener

		connections := make([]*connection, 0, len(endpoint.connections))
		for active := range endpoint.connections {
			connections = append(connections, active)
		}
		endpoint.mu.Unlock()

		var closeErrors []error
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			closeErrors = append(closeErrors, fmt.Errorf("close Docker API listener: %w", err))
		}

		for _, active := range connections {
			if err := active.client.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				closeErrors = append(closeErrors, fmt.Errorf("close Docker API client: %w", err))
			}

			if active.backend != nil {
				if err := active.backend.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
					closeErrors = append(closeErrors, fmt.Errorf("close Docker API backend: %w", err))
				}
			}
		}

		endpoint.wg.Wait()

		if err := removeSocket(endpoint.socketPath, endpoint.socketID); err != nil {
			closeErrors = append(closeErrors, err)
		}

		endpoint.closeErr = errors.Join(closeErrors...)
	})

	return endpoint.closeErr
}

// ActiveConnections returns the number of accepted Docker API connections.
func (endpoint *Endpoint) ActiveConnections() int {
	endpoint.mu.Lock()
	defer endpoint.mu.Unlock()

	return len(endpoint.connections)
}

func (endpoint *Endpoint) startConnection(ctx context.Context, client net.Conn) bool {
	active := &connection{client: client, backend: nil}

	endpoint.mu.Lock()
	defer endpoint.mu.Unlock()

	if endpoint.closed {
		return false
	}

	var release func()
	if endpoint.acquireActivity != nil {
		release = endpoint.acquireActivity("docker_connections")
		if release == nil {
			_ = client.Close()

			return true
		}
	}

	endpoint.connections[active] = struct{}{}
	endpoint.wg.Go(func() {
		if release != nil {
			defer release()
		}

		defer endpoint.finishConnection(active)

		if err := endpoint.relay(ctx, active); err != nil &&
			!errors.Is(err, context.Canceled) &&
			!errors.Is(err, net.ErrClosed) {
			endpoint.logger.DebugContext(
				ctx,
				"Docker API connection ended",
				logKeySocketPath,
				endpoint.socketPath,
				logKeyError,
				err,
			)
		}
	})

	return true
}

func (endpoint *Endpoint) finishConnection(active *connection) {
	_ = active.client.Close()
	if active.backend != nil {
		_ = active.backend.Close()
	}

	endpoint.mu.Lock()
	delete(endpoint.connections, active)
	endpoint.mu.Unlock()
}

func (endpoint *Endpoint) relay(ctx context.Context, active *connection) error {
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	stopWatching := watchDisconnect(active.client, cancel)
	backend, err := endpoint.dial(dialCtx)

	stopWatching()

	if err != nil {
		if dialCtx.Err() != nil {
			return fmt.Errorf("dial Docker API backend: %w", dialCtx.Err())
		}

		return fmt.Errorf("dial Docker API backend: %w", err)
	}

	endpoint.mu.Lock()
	if endpoint.closed {
		endpoint.mu.Unlock()

		_ = backend.Close()

		return net.ErrClosed
	}

	active.backend = backend
	endpoint.mu.Unlock()

	return relayConnections(active.client, backend)
}

type relayResult struct {
	err        error
	peerClosed bool
	clientEOF  bool
}

func relayConnections(client, backend net.Conn) error {
	results := make(chan relayResult, 2)

	// Never send native SHUT_WR into libkrun. A framed guest stream carries EOF as data.
	_, framed := backend.(*guestStream)
	go copyStream(results, "client to backend", backend, client, framed, true)
	go copyStream(results, "backend to client", client, backend, true, false)

	first := <-results
	if first.clientEOF && !first.peerClosed && first.err == nil {
		// Client SHUT_WR does not abandon the response. A later reader close produces no second EOF.
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()

		for !first.peerClosed && first.err == nil {
			select {
			case second := <-results:
				return second.err
			case <-ticker.C:
				first.peerClosed, first.err = peerReadClosed(client)
			}
		}
	}

	if first.err != nil || first.peerClosed {
		_ = client.Close()
		_ = backend.Close()
	}

	second := <-results

	return errors.Join(first.err, second.err)
}

func copyStream(
	results chan<- relayResult,
	direction string,
	destination net.Conn,
	source net.Conn,
	closeDestinationWrite bool,
	detectPeerClose bool,
) {
	_, copyErr := io.Copy(destination, source)

	var err error
	if copyErr != nil && !errors.Is(copyErr, net.ErrClosed) {
		err = fmt.Errorf("relay %s: %w", direction, copyErr)
	}

	if closeDestinationWrite {
		closeErr := closeWrite(destination)
		if closeErr != nil &&
			!errors.Is(closeErr, net.ErrClosed) &&
			!errors.Is(closeErr, syscall.ENOTCONN) &&
			!errors.Is(closeErr, syscall.EPIPE) {
			err = errors.Join(err, fmt.Errorf("half-close %s: %w", direction, closeErr))
		}
	}

	peerClosed := false
	if detectPeerClose && err == nil {
		peerClosed, err = peerReadClosed(source)
	}

	results <- relayResult{err: err, peerClosed: peerClosed, clientEOF: detectPeerClose}
}

func peerReadClosed(conn net.Conn) (bool, error) {
	syscallConn, ok := conn.(syscall.Conn)
	if !ok {
		return false, nil
	}

	rawConn, err := syscallConn.SyscallConn()
	if err != nil {
		return false, fmt.Errorf("inspect Docker API client: %w", err)
	}

	var sendErr error

	if err := rawConn.Control(func(fd uintptr) {
		if fd > uintptr(^uint(0)>>1) {
			sendErr = errors.New("docker API client file descriptor exceeds int range")

			return
		}

		_, sendErr = unix.SendmsgN(int(fd), nil, nil, nil, unix.MSG_NOSIGNAL)
	}); err != nil {
		return false, fmt.Errorf("inspect Docker API client: %w", err)
	}

	if errors.Is(sendErr, syscall.EPIPE) || errors.Is(sendErr, syscall.ECONNRESET) {
		return true, nil
	}

	if sendErr != nil {
		return false, fmt.Errorf("inspect Docker API client read side: %w", sendErr)
	}

	return false, nil
}

func closeWrite(conn net.Conn) error {
	writer, ok := conn.(interface{ CloseWrite() error })
	if !ok {
		return errors.New("connection does not support CloseWrite")
	}

	if err := writer.CloseWrite(); err != nil {
		return fmt.Errorf("close write side: %w", err)
	}

	return nil
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect existing Docker API socket %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("existing Docker API socket path %s is a symlink; remove it manually", path)
	}

	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("existing Docker API socket path %s is not a socket; remove it manually", path)
	}

	socketID, err := socketIdentityFromInfo(path, info)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var dialer net.Dialer

	conn, dialErr := dialer.DialContext(ctx, "unix", path)
	if dialErr == nil {
		_ = conn.Close()

		return fmt.Errorf("docker API socket %s is already accepting connections", path)
	}

	if !errors.Is(dialErr, syscall.ECONNREFUSED) {
		return fmt.Errorf("check whether Docker API socket %s is stale: %w", path, dialErr)
	}

	if err := removeSocket(path, socketID); err != nil {
		return fmt.Errorf("remove stale Docker API socket %s: %w", path, err)
	}

	return nil
}

func inspectSocket(path string) (socketIdentity, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return socketIdentity{}, fmt.Errorf("inspect Docker API socket %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
		return socketIdentity{}, fmt.Errorf("docker API socket %s is not a socket", path)
	}

	if info.Mode().Perm() != 0o600 {
		return socketIdentity{}, fmt.Errorf("docker API socket %s has mode %04o, want 0600", path, info.Mode().Perm())
	}

	return socketIdentityFromInfo(path, info)
}

func socketIdentityFromInfo(path string, info os.FileInfo) (socketIdentity, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return socketIdentity{}, fmt.Errorf("inspect Docker API socket %s identity: unsupported file information", path)
	}

	if int64(stat.Uid) != int64(os.Getuid()) {
		return socketIdentity{}, fmt.Errorf(
			"docker API socket %s is owned by uid %d, want uid %d",
			path,
			stat.Uid,
			os.Getuid(),
		)
	}

	return socketIdentity{device: fmt.Sprint(stat.Dev), inode: stat.Ino}, nil
}

func removeSocket(path string, expected socketIdentity) error {
	parent, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("open Docker API socket directory %s: %w", filepath.Dir(path), err)
	}
	defer func() {
		_ = parent.Close()
	}()

	name := filepath.Base(path)

	info, err := parent.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect Docker API socket %s for removal: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refuse to remove Docker API socket path %s because it is no longer the owned socket", path)
	}

	current, err := socketIdentityFromInfo(path, info)
	if err != nil {
		return err
	}

	if expected != (socketIdentity{}) && current != expected {
		return fmt.Errorf("refuse to remove replaced Docker API socket %s", path)
	}

	if err := parent.Remove(name); err != nil {
		return fmt.Errorf("remove Docker API socket %s: %w", path, err)
	}

	return nil
}
