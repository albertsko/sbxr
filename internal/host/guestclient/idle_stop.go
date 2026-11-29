package guestclient

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// PrepareIdleStop returns a capability only for the exact requested observation.
func (c *Client) PrepareIdleStop(ctx context.Context, id guestapi.IdleIdentity, token [32]byte) (guestapi.IdleStopResponse, error) {
	return c.idleStop(ctx, guestapi.MethodPrepareIdleStop, guestapi.IdleStopResponse{IdleIdentity: id, Fence: ""}, token)
}

func (c *Client) CommitIdleStop(ctx context.Context, fence guestapi.IdleStopResponse, token [32]byte) error {
	_, err := c.idleStop(ctx, guestapi.MethodCommitIdleStop, fence, token)
	return err
}

func (c *Client) AbortIdleStop(ctx context.Context, fence guestapi.IdleStopResponse, token [32]byte) error {
	_, err := c.idleStop(ctx, guestapi.MethodAbortIdleStop, fence, token)
	return err
}

func (c *Client) idleStop(ctx context.Context, method guestapi.Method, fence guestapi.IdleStopResponse, token [32]byte) (guestapi.IdleStopResponse, error) {
	params := guestapi.IdleStopRequest{IdleIdentity: fence.IdleIdentity, Token: hex.EncodeToString(token[:]), Fence: fence.Fence}

	var result guestapi.IdleStopResponse
	if err := c.callWithTimeout(ctx, time.Second, method, params, &result); err != nil {
		return guestapi.IdleStopResponse{}, err
	}

	b, err := hex.DecodeString(result.Fence)
	if err != nil || len(b) != 32 || result.IdleIdentity != fence.IdleIdentity ||
		(method != guestapi.MethodPrepareIdleStop && result.Fence != fence.Fence) {
		return guestapi.IdleStopResponse{}, errors.New("guest idle fence identity mismatch")
	}

	return result, nil
}
