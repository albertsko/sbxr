// Package unixpeer inspects the receive side of a connected Unix stream peer.
package unixpeer

import (
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// ReaderClosed probes without sending or consuming stream bytes.
// EOF on read is insufficient: a peer can close its writer and still expect a response.
func ReaderClosed(conn syscall.Conn) (bool, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false, fmt.Errorf("access Unix stream: %w", err)
	}

	var sendErr error

	if err := raw.Control(func(fd uintptr) {
		if fd > uintptr(^uint(0)>>1) {
			sendErr = errors.New("socket descriptor exceeds int range")
			return
		}

		_, sendErr = unix.SendmsgN(int(fd), nil, nil, nil, unix.MSG_NOSIGNAL|unix.MSG_DONTWAIT)
	}); err != nil {
		return false, fmt.Errorf("inspect Unix stream: %w", err)
	}

	switch {
	case sendErr == nil, errors.Is(sendErr, unix.EAGAIN), errors.Is(sendErr, unix.EINTR):
		return false, nil
	case errors.Is(sendErr, unix.EPIPE), errors.Is(sendErr, unix.ECONNRESET), errors.Is(sendErr, unix.ENOTCONN):
		return true, nil
	default:
		return false, fmt.Errorf("inspect Unix stream peer: %w", sendErr)
	}
}
