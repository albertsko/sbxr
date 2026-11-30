//go:build linux

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

const (
	dockerPort        = 2375
	privateDockerSock = "/run/sbxr/dockerd.sock"
	defaultDockerSock = "/var/run/docker.sock"
)

func main() {
	if err := run(); err != nil {
		panic(err)
	}
}

func run() error {
	listener, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("create vsock listener: %w", err)
	}
	defer func() { _ = unix.Close(listener) }()

	if err := unix.Bind(listener, &unix.SockaddrVM{
		CID:   unix.VMADDR_CID_ANY,
		Port:  dockerPort,
		Flags: 0,
	}); err != nil {
		return fmt.Errorf("bind vsock listener: %w", err)
	}

	if err := unix.Listen(listener, 128); err != nil {
		return fmt.Errorf("listen on vsock: %w", err)
	}

	for {
		clientFD, _, err := unix.Accept4(listener, unix.SOCK_CLOEXEC)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}

			return fmt.Errorf("accept vsock connection: %w", err)
		}

		go relay(clientFD)
	}
}

func relay(clientFD int) {
	client := &fdConn{
		File: os.NewFile(uintptr(clientFD), "docker-vsock"),
		fd:   clientFD,
	}
	defer func() { _ = client.Close() }()

	backend, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: dockerSocket(), Net: "unix"})
	if err != nil {
		return
	}
	defer func() { _ = backend.Close() }()

	results := make(chan error, 2)
	go copyHalf(results, backend, client)
	go copyHalf(results, client, backend)

	firstErr := <-results
	if firstErr != nil {
		_ = client.Close()
		_ = backend.Close()
	}

	secondErr := <-results
	if err := errors.Join(firstErr, secondErr); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "relay Docker connection: %v\n", err)
	}
}

func dockerSocket() string {
	if _, err := os.Stat(privateDockerSock); err == nil {
		return privateDockerSock
	}

	return defaultDockerSock
}

type fdConn struct {
	*os.File
	fd int
}

func (conn *fdConn) CloseWrite() error {
	if err := unix.Shutdown(conn.fd, unix.SHUT_WR); err != nil {
		return fmt.Errorf("shut down vsock write side: %w", err)
	}

	return nil
}

func copyHalf(results chan<- error, destination interface {
	io.Writer
	CloseWrite() error
}, source io.Reader,
) {
	_, copyErr := io.Copy(destination, source)

	closeErr := destination.CloseWrite()
	if errors.Is(closeErr, unix.ENOTCONN) || errors.Is(closeErr, unix.EPIPE) {
		closeErr = nil
	}

	results <- errors.Join(copyErr, closeErr)
}
