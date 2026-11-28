//go:build darwin || linux

package dockerapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

const disconnectPollMilliseconds = 25

func watchDisconnect(conn net.Conn, cancel context.CancelFunc) func() {
	stop := make(chan struct{})
	done := make(chan struct{})

	go func() {
		defer close(done)

		fd, err := duplicateConnFD(conn)
		if err != nil {
			return
		}

		if fd > math.MaxInt32 {
			_ = unix.Close(fd)

			return
		}
		defer func() {
			_ = unix.Close(fd)
		}()

		poll := []unix.PollFd{{
			Fd:      int32(fd), //nolint:gosec // The range check above proves the descriptor fits.
			Events:  unix.POLLHUP | unix.POLLERR,
			Revents: 0,
		}}

		for {
			select {
			case <-stop:
				return
			default:
			}

			poll[0].Revents = 0

			_, err := unix.Poll(poll, disconnectPollMilliseconds)
			if err != nil {
				if err == unix.EINTR {
					continue
				}

				return
			}

			if poll[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
				if pendingData(fd) {
					return
				}

				cancel()

				return
			}
		}
	}()

	return func() {
		close(stop)
		<-done
	}
}

func pendingData(fd int) bool {
	var buffer [1]byte

	n, _, err := unix.Recvfrom(fd, buffer[:], unix.MSG_PEEK|unix.MSG_DONTWAIT)

	return err == nil && n > 0
}

func duplicateConnFD(conn net.Conn) (int, error) {
	connWithSyscall, ok := conn.(interface {
		SyscallConn() (syscall.RawConn, error)
	})
	if !ok {
		return -1, errors.New("connection does not expose a file descriptor")
	}

	syscallConn, err := connWithSyscall.SyscallConn()
	if err != nil {
		return -1, fmt.Errorf("access connection file descriptor: %w", err)
	}

	duplicated := -1

	var duplicateErr error

	if err := syscallConn.Control(func(fd uintptr) {
		duplicated, duplicateErr = unix.Dup(int(fd))
	}); err != nil {
		return -1, fmt.Errorf("control connection file descriptor: %w", err)
	}

	if duplicateErr != nil {
		return -1, fmt.Errorf("duplicate connection file descriptor: %w", duplicateErr)
	}

	unix.CloseOnExec(duplicated)

	return duplicated, nil
}
