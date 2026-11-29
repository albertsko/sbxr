package guestapi

const MethodShellScopes = "Activity.ShellScopes"

// ShellScopesResponse reports populated guest session scopes, not overall guest idleness.
type ShellScopesResponse struct {
	Populated uint32 `json:"populated"`
}
