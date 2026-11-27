// Command sbxr-guest serves systemd-activated sockets in the engine VM.
package main

import (
	"fmt"
	"io"
	"net"
	"os"

	"github.com/mdlayher/vsock"

	"github.com/albertsko/sbxr/internal/protocol/stream"
)

func main() {
	run := func() error { return serve(relayClient) }
	if len(os.Args) == 2 && os.Args[1] == "proxy" {
		run = proxy
	}

	if len(os.Args) == 2 && os.Args[1] == "forward" {
		run = func() error { return serve(forward) }
	}

	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)

		os.Exit(1)
	}
}

func serve(handle func(net.Conn) error) error {
	fd := os.NewFile(3, "systemd-vsock")

	l, err := vsock.FileListener(fd)
	_ = fd.Close()

	if err != nil {
		return fmt.Errorf("open systemd vsock listener: %w", err)
	}

	defer func() { _ = l.Close() }()

	for {
		c, err := l.Accept()
		if err != nil {
			return fmt.Errorf("accept vsock connection: %w", err)
		}

		go func() {
			defer func() { _ = c.Close() }()

			if err := handle(c); err != nil {
				_, _ = fmt.Fprintln(os.Stderr, err)
			}
		}()
	}
}

func relayClient(client net.Conn) error {
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: "/run/docker.sock", Net: "unix"})
	if err != nil {
		return fmt.Errorf("open Docker socket: %w", err)
	}

	defer func() { _ = c.Close() }()

	go func() {
		if err := stream.Receive(c, client); err != nil {
			_ = c.Close()
			return
		}

		_ = c.CloseWrite()
	}()

	if _, err := io.Copy(client, c); err != nil {
		return fmt.Errorf("read Docker response: %w", err)
	}

	return nil
}
