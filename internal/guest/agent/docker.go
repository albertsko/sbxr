package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/albertsko/sbxr/internal/proto/dockerstream"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func (s *Server) serveDocker(ctx context.Context, conn net.Conn) error {
	if err := conn.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return fmt.Errorf("set Docker deadline: %w", err)
	}

	var setup guestapi.DockerSessionRequest
	if err := guestapi.ReadFrame(conn, &setup); err != nil {
		return fmt.Errorf("read Docker session: %w", err)
	}

	if err := validateSessionID(setup.SessionID); err != nil {
		return err
	}

	ctx, cancelSession := context.WithCancel(ctx)
	defer cancelSession()

	s.sessionsMu.Lock()

	_, duplicate := s.dockerSessions[setup.SessionID]
	if !duplicate {
		s.dockerSessions[setup.SessionID] = cancelSession
	}
	s.sessionsMu.Unlock()

	if duplicate {
		return errors.New("duplicate Docker session")
	}

	defer func() { s.sessionsMu.Lock(); delete(s.dockerSessions, setup.SessionID); s.sessionsMu.Unlock() }()

	dialCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()

	backend, err := s.dialDocker(dialCtx)

	ack := struct {
		Error string `json:"error"`
	}{Error: ""}
	if err != nil {
		ack.Error = err.Error()
		s.logger.WarnContext(ctx, "Docker relay:", logKeyError, err)
	} else {
		defer func() { _ = backend.Close() }()
	}

	if err := guestapi.WriteFrame(conn, ack); err != nil {
		return fmt.Errorf("acknowledge Docker dial: %w", err)
	}

	if err != nil {
		return err
	}

	if err := conn.SetDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clear Docker deadline: %w", err)
	}

	if err := dockerstream.RelayGuest(ctx, conn, backend); err != nil {
		return fmt.Errorf("guest Docker relay: %w", err)
	}

	return nil
}

func (s *Server) cancelDockerSession(id string) {
	s.sessionsMu.Lock()
	cancel := s.dockerSessions[id]
	s.sessionsMu.Unlock()

	if cancel != nil {
		cancel()
	}
}
