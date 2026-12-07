package guestclient

import (
	"context"
	"errors"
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

// StopWorkload requests graceful guest shutdown.
func (c *Client) StopWorkload(ctx context.Context) error {
	var response guestapi.ShutdownResponse
	if err := c.callWithTimeout(ctx, 30*time.Second, proto.WorkloadStop, struct{}{}, &response); err != nil {
		return err
	}

	if !response.Accepted {
		return errors.New("guest did not accept workload stop")
	}

	return nil
}
