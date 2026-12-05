package guestclient

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// PrepareIdleStop returns a capability only for the exact requested observation.
func (c *Client) PrepareIdleStop(
	ctx context.Context,
	id guestapi.IdleIdentity,
	token [32]byte,
) (guestapi.IdleStopResponse, error) {
	result, _, err := c.PrepareIdleStopTimed(ctx, id, token)
	return result, err
}

// PrepareIdleStopTimed timestamps the reply before cleanup, using the caller's monotonic clock.
func (c *Client) PrepareIdleStopTimed(
	ctx context.Context,
	id guestapi.IdleIdentity,
	token [32]byte,
) (guestapi.IdleStopResponse, time.Time, error) {
	return prepareIdleFence(ctx, id, token, c.idleStop)
}

type idleRPC func(
	context.Context, guestapi.Method, guestapi.IdleStopResponse, [32]byte,
) (guestapi.IdleStopResponse, error)

func prepareIdleFence(
	ctx context.Context,
	id guestapi.IdleIdentity,
	token [32]byte,
	rpc idleRPC,
) (guestapi.IdleStopResponse, time.Time, error) {
	nonce := NewControlToken()
	attempt := guestapi.IdleStopResponse{IdleIdentity: id, Fence: hex.EncodeToString(nonce[:])}

	prepareCtx, cancel := context.WithTimeout(ctx, guestapi.IdlePrepareTimeout)
	defer cancel()

	response, err := rpc(prepareCtx, guestapi.MethodPrepareIdleStop, attempt, token)
	received := time.Now()

	deadline, _ := prepareCtx.Deadline()
	if err == nil && !received.Before(deadline) {
		err = context.DeadlineExceeded
	}

	if err == nil {
		err = prepareCtx.Err()
	}

	if err == nil && response != attempt {
		err = errors.New("guest prepare did not echo the requested fence")
	}

	if err == nil {
		return response, received, nil
	}

	// Even a missing reply can leave a reservation. Never abort a nonce from an unverified response.
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer stop()

	_, _ = rpc(cleanup, guestapi.MethodAbortIdleStop, attempt, token)

	return guestapi.IdleStopResponse{}, received, err
}

func (c *Client) CommitIdleStop(ctx context.Context, fence guestapi.IdleStopResponse, token [32]byte) error {
	_, err := c.idleStop(ctx, guestapi.MethodCommitIdleStop, fence, token)
	return err
}

func (c *Client) AbortIdleStop(ctx context.Context, fence guestapi.IdleStopResponse, token [32]byte) error {
	_, err := c.idleStop(ctx, guestapi.MethodAbortIdleStop, fence, token)
	return err
}

func (c *Client) idleStop(
	ctx context.Context,
	method guestapi.Method,
	fence guestapi.IdleStopResponse,
	token [32]byte,
) (guestapi.IdleStopResponse, error) {
	params := guestapi.IdleStopRequest{
		IdleIdentity: fence.IdleIdentity,
		Token:        hex.EncodeToString(token[:]),
		Fence:        fence.Fence,
	}

	var result guestapi.IdleStopResponse

	timeout := time.Second
	if method == guestapi.MethodPrepareIdleStop {
		timeout = guestapi.IdlePrepareTimeout
	}

	if err := c.callWithTimeout(ctx, timeout, method, params, &result); err != nil {
		return guestapi.IdleStopResponse{}, err
	}

	b, err := hex.DecodeString(result.Fence)
	if err != nil || len(b) != 32 || result.IdleIdentity != fence.IdleIdentity ||
		result.Fence != fence.Fence {
		return guestapi.IdleStopResponse{}, errors.New("guest idle fence identity mismatch")
	}

	return result, nil
}
