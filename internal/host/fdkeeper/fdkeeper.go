//go:build darwin || linux

package fdkeeper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

var (
	// ErrOwnerActive means another authenticated process still owns a lease.
	ErrOwnerActive = errors.New("network descriptor already has a live owner")
	// ErrUnauthorized means the peer UID does not match the configured owner UID.
	ErrUnauthorized = errors.New("network descriptor owner is not authorized")
)

const (
	responseDescriptor   = byte('F')
	responseOwnerActive  = byte('B')
	responseUnauthorized = byte('U')
)

// Config configures one descriptor custodian.
type Config struct {
	SocketPath string
	FD         int
	OwnerUID   uint32
}

// Server retains and transfers one descriptor to one live owner at a time.
type Server struct {
	listener *net.UnixListener
	held     *os.File
	ownerUID uint32

	mu       sync.Mutex
	owner    *net.UnixConn
	serve    bool
	close    sync.Once
	closeErr error
}

// Listen creates the private control socket and takes ownership of cfg.FD.
func Listen(cfg Config) (*Server, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}

	if err := prepareSocketDirectory(cfg.SocketPath, cfg.OwnerUID); err != nil {
		return nil, err
	}

	address := &net.UnixAddr{Name: cfg.SocketPath, Net: "unix"}

	listener, err := net.ListenUnix("unix", address)
	if err != nil {
		return nil, fmt.Errorf("listen on descriptor keeper socket: %w", err)
	}

	listener.SetUnlinkOnClose(true)

	if err := os.Chmod(cfg.SocketPath, 0o700); err != nil { //nolint:gosec // Only the owner may access the socket.
		_ = listener.Close()
		return nil, fmt.Errorf("chmod descriptor keeper socket: %w", err)
	}

	return &Server{
		listener: listener,
		held:     os.NewFile(uintptr(cfg.FD), "sbxr-network-descriptor"),
		ownerUID: cfg.OwnerUID,
		mu:       sync.Mutex{},
		owner:    nil,
		serve:    false,
		close:    sync.Once{},
		closeErr: nil,
	}, nil
}

// Serve authenticates owners and transfers duplicate descriptors until ctx is canceled.
func (server *Server) Serve(ctx context.Context) error {
	server.mu.Lock()
	if server.serve {
		server.mu.Unlock()
		return errors.New("descriptor keeper server is already serving")
	}

	server.serve = true
	server.mu.Unlock()

	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	stopAccept := context.AfterFunc(serveCtx, func() {
		_ = server.listener.Close()
	})
	defer stopAccept()

	var handlers sync.WaitGroup

	defer func() {
		cancel()
		server.closeOwner()
		handlers.Wait()

		_ = server.Close()
	}()

	for {
		conn, err := server.listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			return fmt.Errorf("accept descriptor owner: %w", err)
		}

		handlers.Go(func() {
			server.handle(serveCtx, conn)
		})
	}
}

// Close releases the listener and retained descriptor.
func (server *Server) Close() error {
	server.close.Do(func() {
		server.closeErr = errors.Join(server.listener.Close(), server.held.Close())
	})

	return server.closeErr
}

func (server *Server) handle(ctx context.Context, conn *net.UnixConn) {
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stop()

	uid, err := peerUID(conn)
	if err != nil || uid != server.ownerUID {
		_, _ = conn.Write([]byte{responseUnauthorized})
		_ = conn.Close()

		return
	}

	if !server.claim(conn) {
		_, _ = conn.Write([]byte{responseOwnerActive})
		_ = conn.Close()

		return
	}
	defer server.release(conn)

	if err := sendDescriptor(conn, int(server.held.Fd())); err != nil {
		_ = conn.Close()
		return
	}

	var control [1]byte
	for {
		if _, err := conn.Read(control[:]); err != nil {
			_ = conn.Close()
			return
		}
	}
}

func (server *Server) claim(conn *net.UnixConn) bool {
	server.mu.Lock()
	defer server.mu.Unlock()

	if server.owner != nil {
		return false
	}

	server.owner = conn

	return true
}

func (server *Server) release(conn *net.UnixConn) {
	server.mu.Lock()
	defer server.mu.Unlock()

	if server.owner == conn {
		server.owner = nil
	}
}

func (server *Server) closeOwner() {
	server.mu.Lock()
	defer server.mu.Unlock()

	if server.owner != nil {
		_ = server.owner.Close()
	}
}

func sendDescriptor(conn *net.UnixConn, fd int) error {
	n, oobn, err := conn.WriteMsgUnix([]byte{responseDescriptor}, unix.UnixRights(fd), nil)
	if err != nil {
		return fmt.Errorf("transfer network descriptor: %w", err)
	}

	if n != 1 || oobn == 0 {
		return fmt.Errorf("transfer network descriptor: wrote %d data bytes and %d control bytes", n, oobn)
	}

	return nil
}

func validateConfig(cfg Config) error {
	var errs []error

	switch {
	case cfg.SocketPath == "":
		errs = append(errs, errors.New("descriptor keeper socket path is empty"))
	case !filepath.IsAbs(cfg.SocketPath):
		errs = append(errs, errors.New("descriptor keeper socket path must be absolute"))
	case len(cfg.SocketPath)+1 > unixSocketPathLimit:
		errs = append(
			errs,
			fmt.Errorf("descriptor keeper socket path exceeds the %d-byte platform limit", unixSocketPathLimit),
		)
	}

	if cfg.FD < 0 {
		errs = append(errs, fmt.Errorf("network descriptor must be non-negative, got %d", cfg.FD))
	} else if _, err := unix.FcntlInt(uintptr(cfg.FD), unix.F_GETFD, 0); err != nil {
		errs = append(errs, fmt.Errorf("network descriptor %d is invalid: %w", cfg.FD, err))
	}

	return errors.Join(errs...)
}

func prepareSocketDirectory(path string, uid uint32) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create descriptor keeper socket directory: %w", err)
	}

	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat descriptor keeper socket directory: %w", err)
	}

	if !info.IsDir() {
		return errors.New("descriptor keeper socket parent is not a directory")
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("descriptor keeper cannot determine socket directory owner")
	}

	if stat.Uid != uid {
		return fmt.Errorf("descriptor keeper socket directory owner is %d, want %d", stat.Uid, uid)
	}

	if info.Mode().Perm() != 0o700 {
		//nolint:gosec // The private control directory must be searchable by its owner.
		if err := os.Chmod(
			dir,
			0o700,
		); err != nil {
			return fmt.Errorf("make descriptor keeper socket directory private: %w", err)
		}
	}

	return nil
}

// Lease keeps exclusive ownership and carries the transferred descriptor.
type Lease struct {
	conn *net.UnixConn
	file *os.File

	close    sync.Once
	closeErr error
}

// Acquire authenticates through the peer UID and receives the retained descriptor.
func Acquire(ctx context.Context, socketPath string) (*Lease, error) {
	dialer := net.Dialer{}

	rawConn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("connect to descriptor keeper: %w", err)
	}

	conn, ok := rawConn.(*net.UnixConn)
	if !ok {
		_ = rawConn.Close()
		return nil, fmt.Errorf("descriptor keeper connection has type %T, want *net.UnixConn", rawConn)
	}

	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()

		close(canceled)
	})

	lease, err := receiveDescriptor(conn)

	if !stop() {
		<-canceled
	}

	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		_ = lease.Close()

		return nil, fmt.Errorf("acquire network descriptor: %w", err)
	}

	return lease, nil
}

// File returns the received duplicate of the retained descriptor.
func (lease *Lease) File() *os.File {
	return lease.file
}

// Close releases the descriptor and the exclusive owner connection.
func (lease *Lease) Close() error {
	lease.close.Do(func() {
		lease.closeErr = errors.Join(lease.file.Close(), lease.conn.Close())
	})

	return lease.closeErr
}

func receiveDescriptor(conn *net.UnixConn) (*Lease, error) {
	var response [1]byte

	oob := make([]byte, unix.CmsgSpace(4))

	n, oobn, _, _, err := conn.ReadMsgUnix(response[:], oob)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("descriptor keeper closed without a response")
		}

		return nil, fmt.Errorf("receive descriptor keeper response: %w", err)
	}

	if n != 1 {
		return nil, fmt.Errorf("descriptor keeper response has %d bytes, want 1", n)
	}

	switch response[0] {
	case responseOwnerActive:
		return nil, ErrOwnerActive
	case responseUnauthorized:
		return nil, ErrUnauthorized
	case responseDescriptor:
	default:
		return nil, fmt.Errorf("descriptor keeper sent unknown response %q", response[0])
	}

	messages, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return nil, fmt.Errorf("parse descriptor control message: %w", err)
	}

	var descriptors []int

	for _, message := range messages {
		rights, err := unix.ParseUnixRights(&message)
		if err != nil {
			closeDescriptors(descriptors)
			return nil, fmt.Errorf("parse transferred descriptor: %w", err)
		}

		descriptors = append(descriptors, rights...)
	}

	if len(descriptors) != 1 {
		closeDescriptors(descriptors)
		return nil, fmt.Errorf("descriptor keeper transferred %d descriptors, want 1", len(descriptors))
	}

	unix.CloseOnExec(descriptors[0])

	file := os.NewFile(uintptr(descriptors[0]), "sbxr-network-owner")
	if file == nil {
		_ = unix.Close(descriptors[0])
		return nil, errors.New("create file for transferred network descriptor")
	}

	return &Lease{
		conn:     conn,
		file:     file,
		close:    sync.Once{},
		closeErr: nil,
	}, nil
}

func closeDescriptors(descriptors []int) {
	for _, fd := range descriptors {
		_ = unix.Close(fd)
	}
}
