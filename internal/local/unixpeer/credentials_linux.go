//go:build linux

package unixpeer

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func peerIdentity(fd int) (Identity, error) {
	credential, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return Identity{}, fmt.Errorf("read SO_PEERCRED: %w", err)
	}

	return Identity{UID: credential.Uid, PID: int(credential.Pid)}, nil
}
