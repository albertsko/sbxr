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
	_, err := c.bindControl(ctx, guestapi.MethodBindControl, bootID, token)
	return err
}

// BindControlCapabilities returns the transport capabilities of the verified guest boot.
func (c *Client) BindControlCapabilities(
	ctx context.Context,
	bootID string,
	token [32]byte,
) (guestapi.BindControlResponse, error) {
	response, err := c.bindControl(ctx, guestapi.MethodBindControlCapabilities, bootID, token)
	if remote, ok := errors.AsType[*RemoteError](err); ok && remote.Code == "unknown_method" {
		return c.bindControl(ctx, guestapi.MethodBindControl, bootID, token)
	}

	return response, err
}

func (c *Client) bindControl(
	ctx context.Context,
	method guestapi.Method,
	bootID string,
	token [32]byte,
) (guestapi.BindControlResponse, error) {
	params := guestapi.BindControlRequest{BootID: bootID, Token: hex.EncodeToString(token[:])}

	var response guestapi.BindControlResponse
	if err := c.call(ctx, method, params, &response); err != nil {
		return guestapi.BindControlResponse{}, err
	}

	if !response.Bound {
		return guestapi.BindControlResponse{}, errors.New("guest agent did not bind control")
	}

	return response, nil
}
