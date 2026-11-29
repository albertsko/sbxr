//go:build !linux

package agent

import (
	"errors"
	"fmt"
	"net"
)

func isHostControlPeer(net.Conn) bool { return false }

// ListenVSock reports that AF_VSOCK is unavailable on non-Linux systems.
func ListenVSock(port uint32) (net.Listener, error) {
	return nil, fmt.Errorf("listen on vsock port %d: %w", port, errors.ErrUnsupported)
}
