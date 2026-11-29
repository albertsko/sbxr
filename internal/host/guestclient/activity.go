package guestclient

import (
	"context"
	"fmt"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// Activity reads one guest observation. Incomplete results are never idle evidence.
func (c *Client) Activity(ctx context.Context) (guestapi.GuestActivity, error) {
	var result guestapi.GuestActivity
	if err := c.callWithTimeout(ctx, time.Second, guestapi.MethodActivity, struct{}{}, &result); err != nil {
		return guestapi.GuestActivity{}, err
	}

	if result.Version != guestapi.ActivityVersion || result.BootID == "" || result.ObserverEpoch == 0 || result.Sequence == 0 {
		return guestapi.GuestActivity{}, fmt.Errorf("invalid guest activity identity or version %d", result.Version)
	}

	return result, nil
}
