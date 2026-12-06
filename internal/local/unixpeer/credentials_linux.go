//go:build linux

package unixpeer

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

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
		credentials, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil {
			peerErr = err
			return
		}

		peer = Identity{UID: credentials.Uid, PID: int(credentials.Pid)}
	}); err != nil {
		return Identity{}, fmt.Errorf("inspect Unix socket peer connection: %w", err)
	}

	if peerErr != nil {
		return Identity{}, fmt.Errorf("inspect Unix socket peer credentials: %w", peerErr)
	}

	return peer, nil
}
