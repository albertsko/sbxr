//go:build darwin || linux

package dockerproxy

import (
	"errors"
	"fmt"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

func tunnelClientFullyClosed(conn net.Conn) (bool, error) {
	address := conn.LocalAddr()
	if address == nil || address.Network() != "unix" {
		// The production non-Unix listener is vsock. The physical-host endpoint
		// suppresses client SHUT_WR, so EOF on the guest side is a full close.
		return true, nil
	}

	syscallConn, ok := conn.(syscall.Conn)
	if !ok {
		return false, nil
	}

	rawConn, err := syscallConn.SyscallConn()
	if err != nil {
		return false, fmt.Errorf("inspect upgraded Docker client: %w", err)
	}

	var sendErr error

	if err := rawConn.Control(func(fd uintptr) {
		if fd > uintptr(^uint(0)>>1) {
			sendErr = errors.New("upgraded Docker client file descriptor exceeds int range")
			return
		}

		_, sendErr = unix.SendmsgN(int(fd), nil, nil, nil, unix.MSG_NOSIGNAL)
	}); err != nil {
		return false, fmt.Errorf("inspect upgraded Docker client: %w", err)
	}

	if errors.Is(sendErr, syscall.EPIPE) || errors.Is(sendErr, syscall.ECONNRESET) {
		return true, nil
	}

	if sendErr != nil {
		return false, fmt.Errorf("inspect upgraded Docker client read side: %w", sendErr)
	}

	return false, nil
}
