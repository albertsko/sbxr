//go:build linux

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
		uid     uint32
		peerErr error
	)

	if err := raw.Control(func(fd uintptr) {
		credentials, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil {
			peerErr = err
			return
		}

		uid = credentials.Uid
	}); err != nil {
		return 0, fmt.Errorf("inspect daemon peer connection: %w", err)
	}

	if peerErr != nil {
		return 0, fmt.Errorf("inspect daemon peer credentials: %w", peerErr)
	}

	return uid, nil
}
