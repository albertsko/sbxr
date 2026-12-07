package dockerstream

import (
	"context"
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

func TestDockerReturnsBytesAfterEOF(t *testing.T) {
	t.Parallel()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	host, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	guest, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()

	backend, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()

	daemon, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer daemon.Close()

	for _, conn := range []net.Conn{host, guest, backend, daemon} {
		_ = conn.SetDeadline(time.Now().Add(time.Second))
	}
	go func() {
		data, _ := io.ReadAll(daemon)
		_, _ = daemon.Write(append(data, '!'))
		_ = daemon.Close()
	}()
	go func() { _ = RelayGuest(t.Context(), guest, backend) }()

	stream := GuestStream(host)
	_, _ = stream.Write([]byte{0, 255, 'x'})
	_ = stream.(interface{ CloseWrite() error }).CloseWrite()

	got, err := io.ReadAll(stream)
	if err != nil || string(got) != string([]byte{0, 255, 'x', '!'}) {
		t.Fatalf("response = %v, error = %v", got, err)
	}
}

func TestDockerDisconnectAfterEOF(t *testing.T) {
	t.Parallel()
	host, guest := tcpPair(t)
	backend, daemon := tcpPair(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- RelayGuest(ctx, guest, backend) }()

	stream := GuestStream(host)
	if err := stream.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if _, err := io.ReadAll(daemon); err != nil {
		t.Fatal(err)
	}

	_ = host.Close()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("relay retained backend after physical disconnect following EOF")
	}
}

func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	first, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = first.Close() })

	second, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = second.Close() })

	_ = first.SetDeadline(time.Now().Add(5 * time.Second))
	_ = second.SetDeadline(time.Now().Add(5 * time.Second))

	return first, second
}

func TestDockerRelayCancellation(t *testing.T) {
	t.Parallel()
	host, guest := tcpPair(t)
	backend, daemon := tcpPair(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- RelayGuest(ctx, guest, backend) }()

	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled relay remained active")
	}

	for _, conn := range []net.Conn{host, daemon} {
		data, err := io.ReadAll(conn)
		if err != nil || len(data) != 0 {
			t.Fatalf("cancelled peer: %q %v", data, err)
		}
	}
}
