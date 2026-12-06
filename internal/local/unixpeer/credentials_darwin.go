//go:build darwin

package unixpeer

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func peerIdentity(fd int) (Identity, error) {
	credential, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return Identity{}, fmt.Errorf("read LOCAL_PEERCRED: %w", err)
	}

	pid, err := unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	if err != nil {
		return Identity{}, fmt.Errorf("read LOCAL_PEERPID: %w", err)
	}

	return Identity{UID: credential.Uid, PID: pid}, nil
}
