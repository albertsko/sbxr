package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"

	"github.com/albertsko/sbxr/internal/protocol/stream"
)

func forward(peer net.Conn) error {
	var header [2]byte
	if _, err := io.ReadFull(peer, header[:]); err != nil {
		return fmt.Errorf("read guest port: %w", err)
	}

	port := binary.BigEndian.Uint16(header[:])
	if port == 0 {
		var action [1]byte

		n, err := io.ReadFull(peer, action[:])
		if err != nil {
			return fmt.Errorf("read guest action: %w", err)
		}

		if action[0] == 2 {
			return forwardUDP(peer)
		}

		if action[0] > 2 {
			return fmt.Errorf("unknown guest action %d", action[0])
		}

		if n == 1 && action[0] == 1 {
			if err := exec.CommandContext(context.Background(), "sync").Run(); err != nil {
				return fmt.Errorf("sync idle guest: %w", err)
			}

			if err := os.WriteFile("/proc/sys/vm/drop_caches", []byte("3"), 0o600); err != nil {
				return fmt.Errorf("reclaim idle cache: %w", err)
			}

			return nil
		}

		if err := exec.CommandContext(context.Background(), "/usr/bin/systemctl", "poweroff", "--no-block").Run(); err != nil {
			return fmt.Errorf("power off: %w", err)
		}

		return nil
	}

	var d net.Dialer

	c, err := d.DialContext(context.Background(), "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		return fmt.Errorf("connect guest port: %w", err)
	}

	defer func() { _ = c.Close() }()

	go func() {
		if err := stream.Receive(c, peer); err != nil {
			_ = c.Close()
			return
		}

		if tcp, ok := c.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}()

	if _, err := io.Copy(peer, c); err != nil {
		return fmt.Errorf("read guest port: %w", err)
	}

	return nil
}

func forwardUDP(peer net.Conn) error {
	var port [2]byte
	if _, err := io.ReadFull(peer, port[:]); err != nil {
		return fmt.Errorf("read UDP port: %w", err)
	}

	var d net.Dialer

	c, err := d.DialContext(context.Background(), "udp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(binary.BigEndian.Uint16(port[:])))))
	if err != nil {
		return fmt.Errorf("connect UDP port: %w", err)
	}

	defer func() { _ = c.Close() }()

	go func() {
		defer func() { _ = c.Close() }()

		buf := make([]byte, 65535)
		for {
			data, err := stream.ReadDatagram(peer, buf)
			if err != nil {
				return
			}

			if _, err = c.Write(data); err != nil {
				return
			}
		}
	}()

	buf := make([]byte, 65535)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return fmt.Errorf("read guest UDP: %w", err)
		}

		if err := stream.WriteDatagram(peer, buf[:n]); err != nil {
			return fmt.Errorf("send UDP reply: %w", err)
		}
	}
}
