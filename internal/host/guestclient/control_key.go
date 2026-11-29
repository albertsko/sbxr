package guestclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// NewControlToken creates a capability for a single guest boot.
func NewControlToken() [32]byte {
	var token [32]byte
	rand.Read(token[:])

	return token
}

// BindControl binds token to bootID, or confirms an existing identical binding.
func (c *Client) BindControl(ctx context.Context, bootID string, token [32]byte) error {
	params := guestapi.BindControlRequest{BootID: bootID, Token: hex.EncodeToString(token[:])}

	var response guestapi.BindControlResponse
	if err := c.call(ctx, guestapi.MethodBindControl, params, &response); err != nil {
		return err
	}

	if !response.Bound {
		return errors.New("guest agent did not bind control")
	}

	return nil
}
