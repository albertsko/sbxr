package guestclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// Shell is a raw terminal stream in the guest.
type Shell struct {
	client    *Client
	sessionID string
	conn      net.Conn
	stopClose func() bool
	closeOnce sync.Once
	closeErr  error
}

// OpenShell starts a root login shell with size as its initial PTY size.
func (c *Client) OpenShell(ctx context.Context, size guestapi.ShellResize) (*Shell, error) {
	if err := validateSize(size); err != nil {
		return nil, err
	}

	sessionID, err := newSessionID()
	if err != nil {
		return nil, err
	}

	handshakeCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(handshakeCtx, "unix", c.socketPath)
	if err != nil {
		return nil, fmt.Errorf("dial guest shell: %w", err)
	}

	stopClose := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	shell := &Shell{
		client:    c,
		sessionID: sessionID,
		conn:      conn,
		stopClose: stopClose,
		closeOnce: sync.Once{},
		closeErr:  nil,
	}

	if deadline, ok := handshakeCtx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			_ = shell.Close()

			return nil, fmt.Errorf("set guest shell handshake deadline: %w", err)
		}
	}

	if err := guestapi.WriteFrame(conn, guestapi.Hello{
		Version: guestapi.ProtocolVersion,
		Stream:  guestapi.StreamShell,
		Shell: &guestapi.ShellSetup{
			SessionID: sessionID,
			Rows:      size.Rows,
			Columns:   size.Columns,
		},
	}); err != nil {
		_ = shell.Close()

		return nil, contextOrError(handshakeCtx, fmt.Errorf("write guest shell hello: %w", err))
	}

	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = shell.Close()

		return nil, fmt.Errorf("clear guest shell handshake deadline: %w", err)
	}

	return shell, nil
}

// Read reads raw terminal output.
func (s *Shell) Read(p []byte) (int, error) {
	//nolint:wrapcheck // Preserve io.EOF and net.Conn deadline errors required by io.Reader.
	return s.conn.Read(p)
}

// Write writes raw terminal input.
func (s *Shell) Write(p []byte) (int, error) {
	//nolint:wrapcheck // Preserve net.Conn short-write and deadline errors required by io.Writer.
	return s.conn.Write(p)
}

// Resize changes the terminal window size.
func (s *Shell) Resize(ctx context.Context, size guestapi.ShellResize) error {
	if err := validateSize(size); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", s.client.socketPath)
	if err != nil {
		return fmt.Errorf("dial guest shell resize stream: %w", err)
	}
	defer func() { _ = conn.Close() }()

	stopClose := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return fmt.Errorf("set guest shell resize deadline: %w", err)
		}
	}

	if err := guestapi.WriteFrame(conn, guestapi.Hello{
		Version: guestapi.ProtocolVersion,
		Stream:  guestapi.StreamShellResize,
		Shell: &guestapi.ShellSetup{
			SessionID: s.sessionID,
			Rows:      0,
			Columns:   0,
		},
	}); err != nil {
		return contextOrError(ctx, fmt.Errorf("write guest shell resize hello: %w", err))
	}

	if err := guestapi.WriteFrame(conn, size); err != nil {
		return contextOrError(ctx, fmt.Errorf("write guest shell resize: %w", err))
	}

	var result guestapi.ShellResizeResult
	if err := guestapi.ReadFrame(conn, &result); err != nil {
		return contextOrError(ctx, fmt.Errorf("read guest shell resize result: %w", err))
	}

	if result.Error != "" {
		return fmt.Errorf("resize guest shell: %s", result.Error)
	}

	return nil
}

// Close closes the shell and its PTY.
func (s *Shell) Close() error {
	s.closeOnce.Do(func() {
		s.stopClose()
		s.closeErr = s.conn.Close()
	})

	return s.closeErr
}

func validateSize(size guestapi.ShellResize) error {
	if size.Rows == 0 || size.Columns == 0 {
		return fmt.Errorf("terminal size must be nonzero: %d rows by %d columns", size.Rows, size.Columns)
	}

	return nil
}

func newSessionID() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("create shell session ID: %w", err)
	}

	return hex.EncodeToString(random[:]), nil
}
