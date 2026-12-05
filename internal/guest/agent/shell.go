package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func (s *Server) serveShell(ctx context.Context, conn net.Conn, setup guestapi.ShellSetup) error {
	session := &shellSession{
		ready: make(chan struct{}),
		pty:   nil,
		err:   nil,
	}
	if !s.addSession(setup.SessionID, session) {
		return fmt.Errorf("shell session %q already exists or admission is closed", setup.SessionID)
	}
	defer s.removeSession(setup.SessionID, session)

	scope := "sbxr-shell-" + setup.SessionID + ".scope"
	if s.config.UnscopedShell {
		scope = ""
	}

	pty, err := startPTY(ctx, s.config.Shell, scope, guestapi.ShellResize{
		Rows:    setup.Rows,
		Columns: setup.Columns,
	})
	session.pty = pty
	session.err = err
	close(session.ready)

	if err != nil {
		return err
	}

	defer pty.close()

	return pty.bridge(conn)
}

func (s *Server) serveShellResize(ctx context.Context, conn net.Conn, sessionID string) error {
	waitCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()

	session := s.waitSession(waitCtx, sessionID)
	if session == nil {
		return writeResizeResult(conn, fmt.Errorf("shell session %q does not exist", sessionID))
	}

	select {
	case <-session.ready:
	case <-ctx.Done():
		return fmt.Errorf("wait for shell session: %w", ctx.Err())
	}

	if session.err != nil {
		return writeResizeResult(conn, session.err)
	}

	for {
		var size guestapi.ShellResize
		if err := guestapi.ReadFrame(conn, &size); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}

			return fmt.Errorf("read shell resize: %w", err)
		}

		var resizeErr error
		if size.Rows == 0 || size.Columns == 0 {
			resizeErr = errors.New("terminal size must be nonzero")
		} else {
			resizeErr = session.pty.resize(size)
		}

		if err := writeResizeResult(conn, resizeErr); err != nil {
			return err
		}
	}
}

func writeResizeResult(conn net.Conn, resizeErr error) error {
	var result guestapi.ShellResizeResult
	if resizeErr != nil {
		result.Error = resizeErr.Error()
	}

	if err := guestapi.WriteFrame(conn, result); err != nil {
		return fmt.Errorf("write shell resize result: %w", err)
	}

	return nil
}

func (s *Server) addSession(id string, session *shellSession) bool {
	s.idleGate.mu.Lock()
	defer s.idleGate.mu.Unlock()

	if s.idleGate.draining {
		return false
	}
	// shellSequence invalidates the fence under the admission lock.
	// Keep its identity so commit or abort can release the proxy reservation.

	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()

	if s.sessions[id] != nil {
		return false
	}

	s.sessions[id] = session
	s.shellSequence++
	close(s.sessionChange)
	s.sessionChange = make(chan struct{})

	return true
}

func (s *Server) removeSession(id string, session *shellSession) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()

	if s.sessions[id] == session {
		delete(s.sessions, id)
		s.shellSequence++
		close(s.sessionChange)
		s.sessionChange = make(chan struct{})
	}
}

func (s *Server) waitSession(ctx context.Context, id string) *shellSession {
	for {
		s.sessionsMu.Lock()
		session := s.sessions[id]
		changed := s.sessionChange
		s.sessionsMu.Unlock()

		if session != nil {
			return session
		}

		select {
		case <-changed:
		case <-ctx.Done():
			return nil
		}
	}
}
