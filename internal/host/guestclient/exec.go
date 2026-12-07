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
func (c *Client) Exec(ctx context.Context, request proto.ExecRequest) (net.Conn, error) {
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

	if err := guestapi.WriteFrame(conn, request); err != nil {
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

	return conn, nil
}
