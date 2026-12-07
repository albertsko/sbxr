package guestclient

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// Exec opens a framed command session after the guest accepts the launch.
func (c *Client) Exec(ctx context.Context, request proto.ExecRequest) (*ExecSession, error) {
	sessionID, err := newSessionID()
	if err != nil {
		return nil, err
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return nil, fmt.Errorf("dial guest exec: %w", err)
	}

	failed := true
	defer func() {
		if failed {
			_ = conn.Close()
		}
	}()

	_ = conn.SetDeadline(time.Now().Add(35 * time.Second))
	if err := guestapi.WriteFrame(
		conn,
		guestapi.Hello{Version: guestapi.ProtocolVersion, Stream: "exec", Shell: nil},
	); err != nil {
		return nil, fmt.Errorf("exec helper: %w", err)
	}

	if err := guestapi.WriteFrame(conn, proto.ExecSetup{SessionID: sessionID, Request: request}); err != nil {
		return nil, fmt.Errorf("exec helper: %w", err)
	}

	var reply guestapi.ShellResizeResult
	if err := guestapi.ReadFrame(conn, &reply); err != nil {
		return nil, fmt.Errorf("exec helper: %w", err)
	}

	if reply.Error != "" {
		return nil, fmt.Errorf("guest exec: %s", reply.Error)
	}

	_ = conn.SetDeadline(time.Time{})
	failed = false

	return &ExecSession{Conn: conn, client: c, id: sessionID}, nil
}

// ExecSession retains the control-plane identity independently of data-stream backpressure.
type ExecSession struct {
	net.Conn
	client *Client
	id     string
}

// Cancel requests the same guest escalation used for a disconnected exec stream.
func (s *ExecSession) Cancel(ctx context.Context) error {
	return CancelWithRetry(ctx, func(attempt context.Context) error {
		return s.client.call(
			attempt,
			guestapi.MethodExecCancel,
			guestapi.ExecCancelRequest{SessionID: s.id},
			&struct{}{},
		)
	})
}
