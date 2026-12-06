//go:build sbxr_guest_test || vm

package guestdist

import (
	"net/http"
	"net/netip"
	"net/url"
)

// VerificationStore supplies loopback-only transport to release-shaped test binaries.
// This constructor is absent from production builds.
func VerificationStore(cache, state, endpoint string) *Store {
	store := NewStore(cache, state)

	parsed, err := url.Parse("http://" + endpoint)
	if err != nil {
		panic("invalid verification registry")
	}

	addr, err := netip.ParseAddr(parsed.Hostname())
	if err != nil || !addr.IsLoopback() || parsed.Path != "/guest" {
		panic("verification registry must be a loopback /guest repository")
	}

	store.client = client{repo: endpoint, transport: http.DefaultTransport}

	return store
}
