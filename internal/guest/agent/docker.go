package agent

import (
	"context"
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
