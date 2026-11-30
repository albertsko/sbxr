package guestclient

import (
	"context"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// ShellScopes counts populated guest shell scopes, including sessions whose PTY has closed.
func (c *Client) ShellScopes(ctx context.Context) (uint32, error) {
	var result guestapi.ShellScopesResponse
	if err := c.call(ctx, guestapi.MethodShellScopes, struct{}{}, &result); err != nil {
		return 0, err
	}

	return result.Populated, nil
}

// UnitActivity reports transient, changed and reload-pending guest units.
func (c *Client) UnitActivity(ctx context.Context) (guestapi.UnitActivity, error) {
	var result guestapi.UnitActivity

	err := c.call(ctx, guestapi.MethodUnitActivity, struct{}{}, &result)

	return result, err
}
