//go:build darwin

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
		peer          Identity
		credentialErr error
	)

	if err := raw.Control(func(fd uintptr) {
		credential, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err != nil {
			credentialErr = err
			return
		}

		peer.UID = credential.Uid
		peer.PID, credentialErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return Identity{}, fmt.Errorf("inspect Unix socket peer connection: %w", err)
	}

	if credentialErr != nil {
		return Identity{}, fmt.Errorf("inspect Unix socket peer credentials: %w", credentialErr)
	}

	return peer, nil
}
