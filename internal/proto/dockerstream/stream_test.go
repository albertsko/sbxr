package dockerstream

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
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

	guest, err := (Listener{listener}).Accept()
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

func TestHalfClosePreservesResponse(t *testing.T) {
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

	conn, err := (Listener{listener}).Accept()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	for _, socket := range []net.Conn{host, conn} {
		if err := socket.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}

	input := conn.(*Input)
	input.Hijack()

	stream := GuestStream(host)
	// Cross the uint16 frame boundary and read all bytes through the real decoder.
	payload := strings.Repeat("x", 65536)
	done := make(chan error, 1)

	go func() {
		if _, err := io.WriteString(stream, payload); err != nil {
			done <- err
			return
		}

		done <- stream.(interface{ CloseWrite() error }).CloseWrite()
	}()

	got, err := io.ReadAll(input)
	if err != nil || string(got) != payload {
		t.Fatalf("input length = %d, error = %v", len(got), err)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if !input.InputEOF() {
		t.Fatal("missing logical EOF")
	}

	if _, err := io.WriteString(input, "after EOF"); err != nil {
		t.Fatal(err)
	}

	if err := input.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	response, err := io.ReadAll(stream)
	if err != nil || string(response) != "after EOF" {
		t.Fatalf("response = %q, error = %v", response, err)
	}

	if err := host.Close(); err != nil {
		t.Fatal(err)
	}

	input.WaitDisconnect()
}
