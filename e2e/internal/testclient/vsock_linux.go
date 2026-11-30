//go:build linux

package testclient

import (
	"context"
	"errors"
	"fmt"
	"math"

	"golang.org/x/sys/unix"
)

func connectVsock(ctx context.Context, cid, port uint32) error {
	socket, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("create vsock socket: %w", err)
	}
	defer func() {
		_ = unix.Close(socket)
	}()

	err = unix.Connect(socket, &unix.SockaddrVM{CID: cid, Port: port, Flags: 0})
	if err == nil {
		return nil
	}

	if !errors.Is(err, unix.EINPROGRESS) {
		return fmt.Errorf("connect to vsock CID %d port %d: %w", cid, port, err)
	}

	if socket < 0 || socket > math.MaxInt32 {
		return fmt.Errorf("vsock socket descriptor %d out of range", socket)
	}

	pollDescriptors := []unix.PollFd{{
		Fd:      int32(socket),
		Events:  unix.POLLOUT,
		Revents: 0,
	}}

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("connect to vsock CID %d port %d: %w", cid, port, err)
		}

		ready, err := unix.Poll(pollDescriptors, 50)
		if errors.Is(err, unix.EINTR) {
			continue
		}

		if err != nil {
			return fmt.Errorf("poll vsock CID %d port %d: %w", cid, port, err)
		}

		if ready == 0 {
			continue
		}

		socketErrno, err := unix.GetsockoptInt(socket, unix.SOL_SOCKET, unix.SO_ERROR)
		if err != nil {
			return fmt.Errorf("read vsock connection result: %w", err)
		}

		if socketErrno != 0 {
			return fmt.Errorf("connect to vsock CID %d port %d: %w", cid, port, unix.Errno(socketErrno))
		}

		return nil
	}
}
