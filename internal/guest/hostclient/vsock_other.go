//go:build !linux

package hostclient

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// DialVSock reports that AF_VSOCK is unavailable on non-Linux systems.
func DialVSock(context.Context) (net.Conn, error) {
	return nil, fmt.Errorf(
		"dial host vsock port %d: %w",
		guestapi.HostPort,
		errors.ErrUnsupported,
	)
}
