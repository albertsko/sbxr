//go:build linux

package dockerapi

import "testing"

func TestPeerReadClosedLinux(t *testing.T) {
	t.Parallel()

	testPeerReadClosed(t)
}
