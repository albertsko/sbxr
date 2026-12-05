package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const (
	defaultStartTimeout = 5 * time.Second
	dialRetryInterval   = 50 * time.Millisecond
)

// ClientOptions configures a daemon client.
type ClientOptions struct {
	SocketPath       string
	Executable       string
	DaemonLogPath    string
	StartTimeout     time.Duration
	DisableAutoStart bool
}

// Client calls the per-user daemon over its Unix socket.
type Client struct {
	options ClientOptions
	startMu sync.Mutex
}

// NewClient returns a daemon client.
func NewClient(options ClientOptions) *Client {
	if options.StartTimeout <= 0 {
		options.StartTimeout = defaultStartTimeout
	}

	return &Client{options: options, startMu: sync.Mutex{}}
}

// NewClientForDirs returns a daemon client that uses dirs and the running executable.
func NewClientForDirs(dirs paths.Dirs) (*Client, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find sbxr executable: %w", err)
	}

	return NewClient(ClientOptions{
		SocketPath:       filepath.Join(dirs.Runtime, "daemon.sock"),
		Executable:       executable,
		DaemonLogPath:    filepath.Join(dirs.State, "logs", "daemon.log"),
		StartTimeout:     defaultStartTimeout,
		DisableAutoStart: false,
	}), nil
}

// Call sends one request and decodes its result.
func (c *Client) Call(ctx context.Context, method api.Method, params, result any) error {
	connection, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_ = connection.Close()
	}()

	const requestID jsonrpc.ID = 1

	writer := jsonrpc.NewWriter(connection)
	if err := writer.WriteRequest(requestID, method, params); err != nil {
		return WrapError(api.ErrorCodeDaemonUnreachable, "send request to daemon", err)
	}

	reader := jsonrpc.NewReader(connection)
	if err := reader.ReadResponse(requestID, result); err != nil {
		if rpcError, ok := errors.AsType[*jsonrpc.Error](err); ok {
			return rpcError
		}

		return WrapError(api.ErrorCodeDaemonUnreachable, "read response from daemon", err)
	}

	return nil
}

// Switch sends one request and returns the connection after a successful protocol switch.
func (c *Client) Switch(
	ctx context.Context,
	method api.Method,
	params, result any,
) (net.Conn, []byte, error) {
	connection, err := c.connect(ctx)
	if err != nil {
		return nil, nil, err
	}

	const requestID jsonrpc.ID = 1

	writer := jsonrpc.NewWriter(connection)
	if err := writer.WriteRequest(requestID, method, params); err != nil {
		_ = connection.Close()
		return nil, nil, WrapError(api.ErrorCodeDaemonUnreachable, "send request to daemon", err)
	}

	reader := jsonrpc.NewReader(connection)

	buffered, err := reader.ReadSwitchResponse(requestID, result)
	if err != nil {
		_ = connection.Close()

		if rpcError, ok := errors.AsType[*jsonrpc.Error](err); ok {
			return nil, nil, rpcError
		}

		return nil, nil, WrapError(api.ErrorCodeDaemonUnreachable, "read response from daemon", err)
	}

	return connection, buffered, nil
}

func (c *Client) connect(ctx context.Context) (net.Conn, error) {
	connection, dialErr := c.dial(ctx)
	if dialErr == nil {
		return connection, nil
	}

	if c.options.DisableAutoStart {
		return nil, WrapError(api.ErrorCodeDaemonUnreachable, "connect to daemon", dialErr)
	}

	c.startMu.Lock()
	defer c.startMu.Unlock()

	connection, dialErr = c.dial(ctx)
	if dialErr == nil {
		return connection, nil
	}

	if err := c.startDaemon(context.WithoutCancel(ctx)); err != nil {
		return nil, WrapError(api.ErrorCodeDaemonUnreachable, "start daemon", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, c.options.StartTimeout)
	defer cancel()

	ticker := time.NewTicker(dialRetryInterval)
	defer ticker.Stop()

	for {
		connection, dialErr = c.dial(waitCtx)
		if dialErr == nil {
			return connection, nil
		}

		select {
		case <-waitCtx.Done():
			return nil, WrapError(
				api.ErrorCodeDaemonUnreachable,
				"wait for daemon socket",
				errors.Join(waitCtx.Err(), dialErr),
			)
		case <-ticker.C:
		}
	}
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	if err := paths.CheckSocketPath(c.options.SocketPath); err != nil {
		return nil, fmt.Errorf("check daemon socket path: %w", err)
	}

	var dialer net.Dialer

	connection, err := dialer.DialContext(ctx, "unix", c.options.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", c.options.SocketPath, err)
	}

	return connection, nil
}

func (c *Client) startDaemon(ctx context.Context) (err error) {
	if c.options.Executable == "" {
		return errors.New("sbxr executable path is empty")
	}

	if c.options.DaemonLogPath == "" {
		return errors.New("daemon log path is empty")
	}

	if err := paths.EnsureRuntime(filepath.Dir(c.options.SocketPath)); err != nil {
		return fmt.Errorf("prepare daemon runtime directory: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(c.options.DaemonLogPath), 0o700); err != nil {
		return fmt.Errorf("create daemon log directory: %w", err)
	}

	logFile, err := os.OpenFile(c.options.DaemonLogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon log: %w", err)
	}
	defer func() {
		err = errors.Join(err, logFile.Close())
	}()

	nullFile, err := os.Open(os.DevNull)
	if err != nil {
		return fmt.Errorf("open null input: %w", err)
	}
	defer func() {
		err = errors.Join(err, nullFile.Close())
	}()

	//nolint:gosec // The executable is os.Executable or an explicit test binary.
	command := exec.CommandContext(
		ctx,
		c.options.Executable,
		"__daemon",
	)
	command.Stdin = nullFile
	command.Stdout = logFile
	command.Stderr = logFile
	//nolint:exhaustruct_v5 // Setsid is the only nonzero process attribute needed.
	command.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}

	if err := command.Start(); err != nil {
		return fmt.Errorf("launch detached daemon: %w", err)
	}

	if err := command.Process.Release(); err != nil {
		return fmt.Errorf("release detached daemon process: %w", err)
	}

	return nil
}

// Relay copies a switched raw stream between input, output, and connection.
func Relay(input io.Reader, output io.Writer, connection net.Conn, buffered []byte) error {
	if len(buffered) > 0 {
		if _, err := output.Write(buffered); err != nil {
			return fmt.Errorf("write buffered shell output: %w", err)
		}
	}

	inputErr := make(chan error, 1)

	go func() {
		_, err := io.Copy(connection, input)
		if unixConnection, ok := connection.(*net.UnixConn); ok {
			closeWriteErr := unixConnection.CloseWrite()
			if errors.Is(closeWriteErr, net.ErrClosed) || errors.Is(closeWriteErr, syscall.ENOTCONN) {
				closeWriteErr = nil
			}

			err = errors.Join(err, closeWriteErr)
		}

		inputErr <- err
	}()

	_, outputErr := io.Copy(output, connection)
	closeErr := connection.Close()

	select {
	case err := <-inputErr:
		return errors.Join(outputErr, closeErr, err)
	default:
		return errors.Join(outputErr, closeErr)
	}
}

// RelayOutput copies a switched read-only stream to output.
func RelayOutput(output io.Writer, connection net.Conn, buffered []byte) error {
	stream := io.MultiReader(bytes.NewReader(buffered), connection)
	_, outputErr := io.Copy(output, stream)
	closeErr := connection.Close()

	return errors.Join(outputErr, closeErr)
}
