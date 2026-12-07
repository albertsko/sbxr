package unixpeer

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDialContext(t *testing.T) {
	t.Parallel()
	//nolint:usetesting // Keep the socket path below the macOS length limit.
	dir, err := os.MkdirTemp("/tmp", "sx-dial-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	path := filepath.Join(dir, "peer.sock")

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	conn, err := DialContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	peer, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()

	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if _, err := peer.Write([]byte("authenticated")); err != nil {
		t.Fatal(err)
	}

	data := make([]byte, 13)
	if _, err := io.ReadFull(conn, data); err != nil || string(data) != "authenticated" {
		t.Fatalf("stream = %q, %v", data, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if conn, err := DialContext(ctx, path); !errors.Is(err, context.Canceled) {
		if conn != nil {
			conn.Close()
		}

		t.Fatalf("cancelled dial: %v", err)
	}

	if conn, err := DialContext(t.Context(), filepath.Join(dir, "absent")); !errors.Is(err, os.ErrNotExist) {
		if conn != nil {
			conn.Close()
		}

		t.Fatalf("missing socket: %v", err)
	}
}
