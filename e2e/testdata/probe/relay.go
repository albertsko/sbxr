package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func relay(service string) {
	switch service {
	case "docker":
		if err := os.MkdirAll("/var/run", 0o750); err != nil {
			panic(err)
		}

		var config net.ListenConfig

		listener, err := config.Listen(context.Background(), "unix", "/var/run/docker.sock")
		if err != nil {
			panic(err)
		}
		defer func() { _ = listener.Close() }()

		fmt.Println("ready")
		echoTCP(listener)
	case "ssh":
		fmt.Println(checkAgent())
	default:
		panic(service)
	}
}

func checkAgent() string {
	path := os.Getenv("SSH_AUTH_SOCK")
	if path == "" {
		return "disabled"
	}

	var dialer net.Dialer

	dialer.Timeout = 5 * time.Second

	conn, err := dialer.DialContext(context.Background(), "unix", path)
	if err != nil {
		panic(err)
	}
	defer func() { _ = conn.Close() }()

	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		panic(err)
	}

	client := agent.NewClient(conn)

	keys, err := client.List()
	if err != nil {
		return "unavailable"
	}

	if len(keys) != 1 {
		panic("expected one mock agent key")
	}

	data := []byte("sbxr relay test")

	sig, err := client.Sign(keys[0], data)
	if err != nil {
		panic(err)
	}

	if err := keys[0].Verify(data, sig); err != nil {
		panic(err)
	}

	return ssh.FingerprintSHA256(keys[0])
}
