package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/mdlayher/vsock"
)

func outbound(ctx context.Context) (*vsock.Conn, error) {
	c, err := vsock.DialContext(ctx, vsock.Host, 3128, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to sbxr egress: %w", err)
	}

	return c, nil
}

func proxy() error {
	ctx := context.Background()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return outbound(ctx) }}
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}

	if err := configureNetwork(ctx); err != nil {
		return err
	}

	if err := configurePorts(ctx, client); err != nil {
		return err
	}

	if err := mountProjects(ctx, client); err != nil {
		return err
	}

	go func() {
		for {
			if err := syncClock(ctx, client); err != nil {
				_, _ = fmt.Fprintln(os.Stderr, err)
			}

			time.Sleep(10 * time.Second)
		}
	}()

	data, err := metadata(ctx, client, "ca.crt")
	if err != nil {
		return err
	}

	if err := os.WriteFile("/usr/local/share/ca-certificates/sbxr.crt", data, 0o644); err != nil { //nolint:gosec // The public CA must be readable by container users.
		return fmt.Errorf("save public CA: %w", err)
	}

	if err := exec.CommandContext(ctx, "/usr/sbin/update-ca-certificates").Run(); err != nil {
		return fmt.Errorf("install public CA: %w", err)
	}

	var lc net.ListenConfig

	l, err := lc.Listen(ctx, "tcp4", ":3128")
	if err != nil {
		return fmt.Errorf("listen for guest proxy clients: %w", err)
	}

	defer func() { _ = l.Close() }()

	notify, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Net: "unixgram", Name: os.Getenv("NOTIFY_SOCKET")})
	if err != nil {
		return fmt.Errorf("open systemd notification socket: %w", err)
	}

	_, err = notify.Write([]byte("READY=1"))
	_ = notify.Close()

	if err != nil {
		return fmt.Errorf("notify systemd: %w", err)
	}

	for {
		c, err := l.Accept()
		if err != nil {
			return fmt.Errorf("accept proxy connection: %w", err)
		}

		go func() {
			defer func() { _ = c.Close() }()

			up, err := outbound(ctx)
			if err != nil {
				return
			}

			defer func() { _ = up.Close() }()

			go func() { _, _ = io.Copy(up, c); _ = up.CloseWrite() }()

			_, _ = io.Copy(c, up)
		}()
	}
}
