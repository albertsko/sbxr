package unixpeer

import (
	"fmt"
	"net"
)

// Identity contains kernel-authenticated Unix socket peer credentials.
type Identity struct {
	UID uint32
	PID int
}

// Credentials reads the connected peer identity from the kernel.
func Credentials(conn *net.UnixConn) (Identity, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return Identity{}, fmt.Errorf("access Unix socket peer connection: %w", err)
	}

	var (
		peer    Identity
		peerErr error
	)

	if err := raw.Control(func(fd uintptr) {
		peer, peerErr = peerIdentity(int(fd))
	}); err != nil {
		return Identity{}, fmt.Errorf("inspect Unix socket peer connection: %w", err)
	}

	if peerErr != nil {
		return Identity{}, fmt.Errorf("inspect Unix socket peer credentials: %w", peerErr)
	}

	return peer, nil
}
