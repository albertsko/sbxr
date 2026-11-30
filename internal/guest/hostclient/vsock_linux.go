package hostclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
)

const dialPollInterval = 50 * time.Millisecond

// DialVSock connects to the physical-host guest API over the contracted vsock port.
func DialVSock(ctx context.Context) (net.Conn, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("create vsock connection: %w", err)
	}

	connected := false
	defer func() {
		if !connected {
			_ = unix.Close(fd)
		}
	}()

	remote := &unix.SockaddrVM{
		CID:   unix.VMADDR_CID_HOST,
		Port:  guestapi.HostPort,
		Flags: 0,
	}
	if err := unix.Connect(fd, remote); err != nil && !errors.Is(err, unix.EINPROGRESS) {
		return nil, fmt.Errorf("connect to host vsock port %d: %w", guestapi.HostPort, err)
	}

	if err := waitForConnect(ctx, fd); err != nil {
		return nil, err
	}

	localAddr, err := socketAddress(fd, false)
	if err != nil {
		return nil, fmt.Errorf("read local vsock address: %w", err)
	}

	remoteAddr, err := socketAddress(fd, true)
	if err != nil {
		return nil, fmt.Errorf("read remote vsock address: %w", err)
	}

	connected = true

	return &vsockConn{
		file:   os.NewFile(uintptr(fd), "host-vsock"),
		local:  localAddr,
		remote: remoteAddr,
	}, nil
}

func waitForConnect(ctx context.Context, fd int) error {
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("connect to host vsock port %d: %w", guestapi.HostPort, err)
		}

		timeout := dialPollInterval
		if deadline, ok := ctx.Deadline(); ok {
			timeout = min(timeout, time.Until(deadline))
		}

		if timeout <= 0 {
			return fmt.Errorf("connect to host vsock port %d: %w", guestapi.HostPort, context.DeadlineExceeded)
		}

		milliseconds := max(int(timeout.Round(time.Millisecond)/time.Millisecond), 1)
		pollFD := []unix.PollFd{{
			Fd:      int32(fd), // #nosec G115 -- Linux file descriptors are signed 32-bit integers.
			Events:  unix.POLLOUT,
			Revents: 0,
		}}

		ready, err := unix.Poll(pollFD, milliseconds)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}

			return fmt.Errorf("poll host vsock connection: %w", err)
		}

		if ready == 0 {
			continue
		}

		socketErr, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ERROR)
		if err != nil {
			return fmt.Errorf("read host vsock connection error: %w", err)
		}

		if socketErr != 0 {
			return fmt.Errorf("connect to host vsock port %d: %w", guestapi.HostPort, unix.Errno(socketErr))
		}

		return nil
	}
}

func socketAddress(fd int, peer bool) (vsockAddr, error) {
	var (
		address unix.Sockaddr
		err     error
	)

	if peer {
		address, err = unix.Getpeername(fd)
	} else {
		address, err = unix.Getsockname(fd)
	}

	if err != nil {
		return vsockAddr{}, fmt.Errorf("read vsock socket address: %w", err)
	}

	vm, ok := address.(*unix.SockaddrVM)
	if !ok {
		return vsockAddr{}, fmt.Errorf("unexpected socket address %T", address)
	}

	return vsockAddr{CID: vm.CID, Port: vm.Port}, nil
}

type vsockConn struct {
	file   *os.File
	local  vsockAddr
	remote vsockAddr
}

func (c *vsockConn) Read(payload []byte) (int, error) {
	//nolint:wrapcheck // Preserve os.File errors required by the net.Conn contract.
	return c.file.Read(payload)
}

func (c *vsockConn) Write(payload []byte) (int, error) {
	//nolint:wrapcheck // Preserve os.File errors required by the net.Conn contract.
	return c.file.Write(payload)
}

func (c *vsockConn) Close() error {
	//nolint:wrapcheck // Preserve os.File errors required by the net.Conn contract.
	return c.file.Close()
}

func (c *vsockConn) LocalAddr() net.Addr {
	return c.local
}

func (c *vsockConn) RemoteAddr() net.Addr {
	return c.remote
}

func (c *vsockConn) SetDeadline(deadline time.Time) error {
	//nolint:wrapcheck // Preserve os.File errors required by the net.Conn contract.
	return c.file.SetDeadline(deadline)
}

func (c *vsockConn) SetReadDeadline(deadline time.Time) error {
	//nolint:wrapcheck // Preserve os.File errors required by the net.Conn contract.
	return c.file.SetReadDeadline(deadline)
}

func (c *vsockConn) SetWriteDeadline(deadline time.Time) error {
	//nolint:wrapcheck // Preserve os.File errors required by the net.Conn contract.
	return c.file.SetWriteDeadline(deadline)
}

type vsockAddr struct {
	CID  uint32
	Port uint32
}

func (a vsockAddr) Network() string {
	return "vsock"
}

func (a vsockAddr) String() string {
	return fmt.Sprintf("%d:%d", a.CID, a.Port)
}
