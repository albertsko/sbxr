//go:build darwin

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
		peer          shellPeer
		credentialErr error
	)

	if err := raw.Control(func(fd uintptr) {
		credential, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err != nil {
			credentialErr = err
			return
		}

		peer.uid = credential.Uid
		peer.pid, credentialErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return shellPeer{}, fmt.Errorf("inspect daemon peer connection: %w", err)
	}

	if credentialErr != nil {
		return shellPeer{}, fmt.Errorf("inspect daemon peer credentials: %w", credentialErr)
	}

	return peer, nil
}
