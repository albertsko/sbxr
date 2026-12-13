package guest

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func startSSH(token string) (string, error) {
	if token == "" {
		return "", errors.New("missing SSH relay boot token")
	}

	dir, err := os.MkdirTemp("/run", "ssh-")
	if err != nil {
		return "", fmt.Errorf("create SSH socket directory: %w", err)
	}

	path := filepath.Join(dir, "agent")

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		_ = os.Remove(dir)

		return "", fmt.Errorf("listen for SSH clients: %w", err)
	}

	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		_ = os.Remove(dir)

		return "", fmt.Errorf("protect SSH socket: %w", err)
	}

	go func() {
		for {
			client, err := listener.AcceptUnix()
			if err != nil {
				return
			}

			go forwardSSH(client, token)
		}
	}()

	return path, nil
}

func forwardSSH(client *net.UnixConn, token string) {
	defer func() { _ = client.Close() }()

	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return
	}

	addr := &unix.SockaddrVM{}
	addr.CID = unix.VMADDR_CID_HOST
	addr.Port = 1025

	if unix.Connect(fd, addr) != nil || unix.SetNonblock(fd, true) != nil {
		_ = unix.Close(fd)

		return
	}

	owner := os.NewFile(uintptr(fd), "ssh-vsock")
	defer func() { _ = owner.Close() }()

	bridgeSSH(client, owner, token)
}

func bridgeSSH(client, owner io.ReadWriteCloser, token string) {
	if _, err := io.WriteString(owner, token); err != nil {
		return
	}

	go func() {
		_, _ = io.Copy(owner, client)
		_ = owner.Close()
	}()

	_, _ = io.Copy(client, owner)
}
