package dockerproxy

import (
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

func TestGuestInputHTTPSeesOnlyPhysicalEOF(t *testing.T) {
	t.Parallel()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	host, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = host.Close() })

	guest, err := (guestListener{listener}).Accept()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = guest.Close() })

	if _, err := host.Write([]byte{0, 0, 1, 'x', 0, 0, 0}); err != nil {
		t.Fatal(err)
	}

	var b [1]byte
	if _, err := io.ReadFull(guest, b[:]); err != nil || b[0] != 'x' {
		t.Fatalf("input = %q, err = %v", b, err)
	}

	if err := guest.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}

	if _, err := guest.Read(b[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("ordinary HTTP saw read completion on logical EOF: %v", err)
	}

	if err := host.Close(); err != nil {
		t.Fatal(err)
	}

	if err := guest.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	if _, err := guest.Read(b[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("ordinary HTTP did not see physical disconnect: %v", err)
	}
}
