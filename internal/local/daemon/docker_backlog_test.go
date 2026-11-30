package daemon

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestGuestDockerBacklog(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "d")

	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = unix.Close(fd) })

	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: path}); err != nil {
		t.Fatal(err)
	}

	if err := unix.Listen(fd, 1); err != nil {
		t.Fatal(err)
	}

	var dialer net.Dialer

	for range 8 {
		conn, err := dialer.DialContext(t.Context(), "unix", path)
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ECONNREFUSED) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = conn.Close() })
	}

	// With no accepting reader, a full backlog must wait for capacity or cancellation.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	conn, err := dialGuestDocker(ctx, path)
	if conn != nil {
		_ = conn.Close()

		t.Fatal("dial succeeded without backlog capacity")
	}

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("full backlog returned %v, want caller deadline", err)
	}

	accepted, _, err := unix.Accept(fd)
	if err != nil {
		t.Fatal(err)
	}

	_ = unix.Close(accepted)

	conn, err = dialGuestDocker(t.Context(), path)
	if err != nil {
		t.Fatalf("dial after draining backlog: %v", err)
	}

	_ = conn.Close()
}
