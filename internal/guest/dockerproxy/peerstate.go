//go:build darwin || linux

package dockerproxy

import (
	"errors"
	"fmt"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

const unixNetwork = "unix"

func tunnelClientFullyClosed(conn net.Conn) (bool, error) {
	address := conn.LocalAddr()
	if address == nil || address.Network() != unixNetwork {
		// The production non-Unix listener is vsock. The physical-host endpoint
		// suppresses client SHUT_WR, so EOF on the guest side is a full close.
		return true, nil
	}

	return peerReaderClosed(conn)
}

// AF_VSOCK checks peer receive shutdown before enqueueing bytes, including for an empty send.
// POLLRDHUP or EOF only identifies a closed writer; even a full remote shutdown need not report POLLHUP.
func peerReaderClosed(conn net.Conn) (bool, error) {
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

		_, sendErr = unix.SendmsgN(int(fd), nil, nil, nil, unix.MSG_NOSIGNAL|unix.MSG_DONTWAIT)
	}); err != nil {
		return false, fmt.Errorf("inspect upgraded Docker client: %w", err)
	}

	if errors.Is(sendErr, syscall.EPIPE) || errors.Is(sendErr, syscall.ECONNRESET) || errors.Is(sendErr, syscall.ENOTCONN) {
		return true, nil
	}

	if sendErr != nil {
		return false, fmt.Errorf("inspect upgraded Docker client read side: %w", sendErr)
	}

	return false, nil
}
