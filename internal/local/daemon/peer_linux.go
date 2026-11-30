//go:build linux

package daemon

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

func socketPeer(conn *net.UnixConn) (shellPeer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return shellPeer{}, fmt.Errorf("access daemon peer connection: %w", err)
	}

	var (
		peer    shellPeer
		peerErr error
	)

	if err := raw.Control(func(fd uintptr) {
		credentials, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil {
			peerErr = err
			return
		}

		peer = shellPeer{uid: credentials.Uid, pid: int(credentials.Pid)}
	}); err != nil {
		return shellPeer{}, fmt.Errorf("inspect daemon peer connection: %w", err)
	}

	if peerErr != nil {
		return shellPeer{}, fmt.Errorf("inspect daemon peer credentials: %w", peerErr)
	}

	return peer, nil
}
