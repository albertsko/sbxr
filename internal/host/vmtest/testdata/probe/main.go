package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

const (
	dialTimeout = 500 * time.Millisecond
	payloadText = "SBXR_DOCKER_RUN_OK"
)

func main() {
	if len(os.Args) < 2 {
		fail("usage: vm-probe <payload|connect|listen|traffic> [address]")
	}

	switch os.Args[1] {
	case "check-local-binding":
		if err := checkLocalBinding(); err != nil {
			fail("%v", err)
		}
	case "await-release":
		listener, err := net.Listen("tcp4", "127.0.0.1:34001")
		if err != nil {
			fail("%v", err)
		}
		defer listener.Close()
		conn, err := listener.Accept()
		if err != nil {
			fail("%v", err)
		}
		conn.Close()
	case "release":
		conn, err := net.DialTimeout("tcp4", "127.0.0.1:34001", dialTimeout)
		if err != nil {
			fail("%v", err)
		}
		conn.Close()
	case "payload":
		fmt.Println(payloadText)
	case "connect":
		if len(os.Args) != 3 {
			fail("usage: vm-probe connect <address>")
		}
		if err := connect(os.Args[2]); err != nil {
			fail("%v", err)
		}
	case "listen":
		if len(os.Args) != 3 {
			fail("usage: vm-probe listen <address>")
		}
		if err := listen(os.Args[2]); err != nil {
			fail("%v", err)
		}
	case "traffic":
		if len(os.Args) != 3 {
			fail("usage: vm-probe traffic <address>")
		}
		for {
			_ = connect(os.Args[2])
			time.Sleep(20 * time.Millisecond)
		}
	default:
		fail("unknown command %q", os.Args[1])
	}
}

func listen(address string) error {
	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(context.Background(), "tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}
	defer func() { _ = listener.Close() }()

	for {
		conn, err := listener.Accept()
		if err != nil {
			return fmt.Errorf("accept on %s: %w", address, err)
		}

		go func() {
			defer conn.Close()
			_, _ = io.Copy(conn, conn)
		}()
	}
}

func connect(address string) error {
	conn, err := net.DialTimeout("tcp", address, dialTimeout)
	if err != nil {
		return fmt.Errorf("dial %s: %w", address, err)
	}
	defer func() { _ = conn.Close() }()

	if err := conn.SetDeadline(time.Now().Add(dialTimeout)); err != nil {
		return fmt.Errorf("set deadline: %w", err)
	}

	request := []byte("sbxr-vm-probe")
	if _, err := conn.Write(request); err != nil {
		return fmt.Errorf("write probe: %w", err)
	}

	response := make([]byte, len(request))
	if _, err := io.ReadFull(conn, response); err != nil {
		return fmt.Errorf("read probe: %w", err)
	}

	if !bytes.Equal(response, request) {
		return fmt.Errorf("echo response = %q, want %q", response, request)
	}

	return nil
}

func fail(format string, args ...any) {
	_, _ = fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
