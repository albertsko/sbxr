//go:build darwin || linux

package dockerapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func watchDisconnect(conn net.Conn, cancel context.CancelFunc) func() {
	fd, err := duplicateConnFD(conn)
	if err != nil || fd > math.MaxInt32 {
		if fd >= 0 {
			_ = unix.Close(fd)
		}

		return func() {}
	}

	stopReader, stopWriter, err := os.Pipe()
	if err != nil {
		_ = unix.Close(fd)

		return func() {}
	}

	done := make(chan struct{})
	go pollDisconnect(fd, stopReader, cancel, done)

	return func() {
		_ = stopWriter.Close()

		<-done
	}
}

func pollDisconnect(fd int, stopReader *os.File, cancel context.CancelFunc, done chan<- struct{}) {
	defer close(done)
	defer func() {
		_ = unix.Close(fd)
		_ = stopReader.Close()
	}()

	stopFD := stopReader.Fd()
	if stopFD > math.MaxInt32 {
		return
	}

	poll := []unix.PollFd{
		{
			Fd:      int32(fd), //nolint:gosec // watchDisconnect proves the descriptor fits.
			Events:  unix.POLLHUP | unix.POLLERR,
			Revents: 0,
		},
		{
			Fd:      int32(stopFD),
			Events:  unix.POLLIN | unix.POLLHUP | unix.POLLERR,
			Revents: 0,
		},
	}

	for {
		_, err := unix.Poll(poll, -1)
		if err != nil {
			if err == unix.EINTR {
				continue
			}

			return
		}

		if poll[1].Revents != 0 {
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
