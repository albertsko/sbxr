package guestclient

import (
	"context"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// Workload calls a normal-boot workload operation.
func (c *Client) Workload(ctx context.Context, method string, params any) (proto.Status, error) {
	var status proto.Status

	err := c.callWithTimeout(ctx, 30*time.Second, guestapi.Method(method), params, &status)

	return status, err
}
