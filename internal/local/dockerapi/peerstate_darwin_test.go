//go:build darwin

package dockerapi

import "testing"

func TestPeerReadClosedDarwin(t *testing.T) {
	t.Parallel()

	testPeerReadClosed(t)
}
