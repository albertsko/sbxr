package agent

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// ListenVSock listens on port for connections from the physical host.
func ListenVSock(port uint32) (net.Listener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("create vsock listener: %w", err)
	}

	listener := &vsockListener{
		fd: fd,
		addr: vsockAddr{
			CID:  unix.VMADDR_CID_ANY,
			Port: port,
		},
		fdMu:      sync.Mutex{},
		closed:    atomic.Bool{},
		closeOnce: sync.Once{},
		closeErr:  nil,
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{
		CID:   listener.addr.CID,
		Port:  listener.addr.Port,
		Flags: 0,
	}); err != nil {
		_ = unix.Close(fd)

		return nil, fmt.Errorf("bind vsock port %d: %w", port, err)
	}

	if err := unix.Listen(fd, unix.SOMAXCONN); err != nil {
		_ = unix.Close(fd)

		return nil, fmt.Errorf("listen on vsock port %d: %w", port, err)
	}

	return listener, nil
}

type vsockListener struct {
	fd        int
	addr      vsockAddr
	fdMu      sync.Mutex
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

func (l *vsockListener) Accept() (net.Conn, error) {
	for {
		if l.closed.Load() {
			return nil, net.ErrClosed
		}

		l.fdMu.Lock()

		fd, remote, err := unix.Accept4(l.fd, unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK)
		if errors.Is(err, unix.EAGAIN) {
			// Linux file descriptors use signed 32-bit integers.
			_, pollErr := unix.Poll([]unix.PollFd{{
				Fd:      int32(l.fd), // #nosec G115
				Events:  unix.POLLIN,
				Revents: 0,
			}}, 100)
			l.fdMu.Unlock()

			if pollErr != nil && !errors.Is(pollErr, unix.EINTR) {
				return nil, fmt.Errorf("poll vsock listener: %w", pollErr)
			}

			continue
		}
		l.fdMu.Unlock()

		if err != nil {
			if l.closed.Load() {
				return nil, net.ErrClosed
			}

			if err == unix.EINTR {
				continue
			}

			return nil, fmt.Errorf("accept vsock connection: %w", err)
		}

		remoteAddr, ok := sockaddrVM(remote)
		if !ok {
			_ = unix.Close(fd)

			return nil, fmt.Errorf("accept vsock connection: unexpected remote address %T", remote)
		}

		local, err := unix.Getsockname(fd)
		if err != nil {
			_ = unix.Close(fd)

			return nil, fmt.Errorf("read local vsock address: %w", err)
		}

		localAddr, ok := sockaddrVM(local)
		if !ok {
			_ = unix.Close(fd)

			return nil, fmt.Errorf("accept vsock connection: unexpected local address %T", local)
		}

		return &vsockConn{
			file:   os.NewFile(uintptr(fd), "vsock"),
			local:  localAddr,
			remote: remoteAddr,
		}, nil
	}
}

func (l *vsockListener) Close() error {
	l.closeOnce.Do(func() {
		l.closed.Store(true)
		l.fdMu.Lock()
		defer l.fdMu.Unlock()

		l.closeErr = unix.Close(l.fd)
	})

	return l.closeErr
}

func (l *vsockListener) Addr() net.Addr {
	return l.addr
}

type vsockConn struct {
	file   *os.File
	local  vsockAddr
	remote vsockAddr
}

func isHostControlPeer(conn net.Conn) bool {
	peer, ok := conn.(*vsockConn)
	return ok && peer.remote.CID == unix.VMADDR_CID_HOST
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

// SyscallConn borrows the accepted socket. The os.File retains ownership through Close.
func (c *vsockConn) SyscallConn() (syscall.RawConn, error) {
	raw, err := c.file.SyscallConn()
	if err != nil {
		return nil, fmt.Errorf("access vsock connection: %w", err)
	}

	return raw, nil
}

func (c *vsockConn) CloseRead() error {
	return c.shutdown(unix.SHUT_RD)
}

func (c *vsockConn) CloseWrite() error {
	return c.shutdown(unix.SHUT_WR)
}

func (c *vsockConn) shutdown(how int) error {
	rawConn, err := c.file.SyscallConn()
	if err != nil {
		return fmt.Errorf("access vsock connection: %w", err)
	}

	var shutdownErr error

	if err := rawConn.Control(func(fd uintptr) {
		shutdownErr = unix.Shutdown(int(fd), how) // #nosec G115 -- Linux file descriptors are signed 32-bit integers.
	}); err != nil {
		return fmt.Errorf("access vsock connection: %w", err)
	}

	if shutdownErr != nil {
		return fmt.Errorf("shut down vsock connection: %w", shutdownErr)
	}

	return nil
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

func sockaddrVM(address unix.Sockaddr) (vsockAddr, bool) {
	vm, ok := address.(*unix.SockaddrVM)
	if !ok {
		return vsockAddr{}, false
	}

	return vsockAddr{CID: vm.CID, Port: vm.Port}, true
}
