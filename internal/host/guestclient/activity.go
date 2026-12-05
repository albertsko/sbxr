package guestclient

import (
	"context"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// DropCleanCache schedules a best-effort advisory. Its reply is never activity evidence.
func (c *Client) DropCleanCache(ctx context.Context, bootID string, token [32]byte) error {
	params := guestapi.BindControlRequest{BootID: bootID, Token: hex.EncodeToString(token[:])}

	return c.callWithTimeout(ctx, time.Second, guestapi.MethodDropCleanCache, params, &struct{}{})
}

// Activity reads one guest observation. Incomplete results are never idle evidence.
func (c *Client) Activity(ctx context.Context) (guestapi.GuestActivity, error) {
	var result guestapi.GuestActivity
	if err := c.callWithTimeout(ctx, time.Second, guestapi.MethodActivity, struct{}{}, &result); err != nil {
		return guestapi.GuestActivity{}, err
	}

	if result.Version != guestapi.ActivityVersion || result.BootID == "" || result.ObserverEpoch == 0 ||
		result.Sequence == 0 {
		return guestapi.GuestActivity{}, fmt.Errorf("invalid guest activity identity or version %d", result.Version)
	}

	return result, nil
}
