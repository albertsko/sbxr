package agent

import (
	"context"
	"fmt"
	"net"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func (s *Server) forwardTrust(
	ctx context.Context,
	request guestapi.Request,
) (guestapi.Response, error) {
	callCtx, cancel := context.WithTimeout(ctx, s.config.TrustWait)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(callCtx, "unix", s.config.TrustSocket)
	if err != nil {
		return guestapi.Response{}, fmt.Errorf("connect to guest trust manager: %w", err)
	}
	defer func() { _ = conn.Close() }()

	stopClose := context.AfterFunc(callCtx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	if deadline, ok := callCtx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return guestapi.Response{}, fmt.Errorf("set guest trust manager deadline: %w", err)
		}
	}

	if err := guestapi.WriteFrame(conn, request); err != nil {
		return guestapi.Response{}, fmt.Errorf("write guest trust request: %w", err)
	}

	var response guestapi.Response
	if err := guestapi.ReadFrame(conn, &response); err != nil {
		return guestapi.Response{}, fmt.Errorf("read guest trust response: %w", err)
	}

	if response.ID != request.ID {
		return guestapi.Response{}, fmt.Errorf(
			"guest trust response ID = %d, want %d",
			response.ID,
			request.ID,
		)
	}

	return response, nil
}
