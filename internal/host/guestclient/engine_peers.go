package guestclient

import (
	"context"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// EnginePeers counts direct private-socket clients observed by the guest.
func (c *Client) EnginePeers(ctx context.Context) (uint32, error) {
	var result guestapi.EnginePeers
	if err := c.call(ctx, guestapi.MethodEnginePeers, struct{}{}, &result); err != nil {
		return 0, err
	}

	return result.Direct, nil
}
