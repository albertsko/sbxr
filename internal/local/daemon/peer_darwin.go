//go:build darwin

package daemon

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("access daemon peer connection: %w", err)
	}

	var (
		uid           uint32
		credentialErr error
	)

	if err := raw.Control(func(fd uintptr) {
		credential, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err != nil {
			credentialErr = err
			return
		}

		uid = credential.Uid
	}); err != nil {
		return 0, fmt.Errorf("inspect daemon peer connection: %w", err)
	}

	if credentialErr != nil {
		return 0, fmt.Errorf("inspect daemon peer credentials: %w", credentialErr)
	}

	return uid, nil
}
