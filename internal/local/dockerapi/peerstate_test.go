package dockerapi

import (
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Observe completion of the relay's first peer-state probe, not just entry into io.Copy.
type observedRelayClient struct {
	*net.UnixConn

	probed chan struct{}
	once   sync.Once
}

func (c *observedRelayClient) SyscallConn() (syscall.RawConn, error) {
	raw, err := c.UnixConn.SyscallConn()
	if err != nil {
		return nil, fmt.Errorf("observe socket: %w", err)
	}

	return observedControl{raw, func() { c.once.Do(func() { close(c.probed) }) }}, nil
}

type observedControl struct {
	syscall.RawConn

	after func()
}

func (c observedControl) Control(f func(uintptr)) error {
	defer c.after()

	if err := c.RawConn.Control(f); err != nil {
		return fmt.Errorf("observe peer probe: %w", err)
	}

	return nil
}

func TestRelayDetectsReaderLossAfterObservedWriteHalfClose(t *testing.T) {
	t.Parallel()

	dir := shortSocketDir(t)

	listener := listenUnix(t, filepath.Join(dir, "client.sock"))
	defer func() { _ = listener.Close() }()

	client := dialUnix(t, listener.Addr().String())
	defer func() { _ = client.Close() }()

	server, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = server.Close() }()

	backendListener := listenUnix(t, filepath.Join(dir, "backend.sock"))
	defer func() { _ = backendListener.Close() }()

	backend := dialUnix(t, backendListener.Addr().String())
	defer func() { _ = backend.Close() }()

	engine, err := backendListener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = engine.Close() }()

	observed := &observedRelayClient{UnixConn: server, probed: make(chan struct{}), once: sync.Once{}}
	done := make(chan error, 1)

	go func() { done <- relayConnections(observed, backend) }()

	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-observed.probed:
	case <-time.After(time.Second):
		t.Fatal("relay did not inspect client EOF")
	}

	// The first probe found a live reader. The engine can still send it response bytes.
	if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	if _, err := engine.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}

	var buf [1]byte
	if _, err := io.ReadFull(client, buf[:]); err != nil || buf[0] != 'x' {
		t.Fatalf("response after half-close: %q, %v", buf, err)
	}

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}

	if err := engine.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	if _, err := engine.Read(buf[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("silent backend did not receive EOF on subsequent client loss: %v", err)
	}

	select {
	case err := <-done:
		if err != nil && !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("relay goroutines did not exit")
	}
}

func TestRelayEncodesGuestInputEOFWithoutClosingResponse(t *testing.T) {
	t.Parallel()

	dir := shortSocketDir(t)
	pair := func(name string) (*net.UnixConn, *net.UnixConn) {
		listener := listenUnix(t, filepath.Join(dir, name))
		t.Cleanup(func() { _ = listener.Close() })
		client := dialUnix(t, listener.Addr().String())

		server, err := listener.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}

		for _, socket := range []*net.UnixConn{client, server} {
			t.Cleanup(func() { _ = socket.Close() })

			if err := socket.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
		}

		return client, server
	}

	client, physical := pair("physical")
	backend, guest := pair("guest")

	done := make(chan error, 1)
	go func() { done <- relayConnections(physical, GuestStream(backend)) }()

	if _, err := client.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}

	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	var frames [7]byte
	if _, err := io.ReadFull(guest, frames[:]); err != nil || string(frames[:]) != "\x00\x00\x01x\x00\x00\x00" {
		t.Fatalf("guest input = %x, err = %v", frames, err)
	}

	if _, err := guest.Write([]byte("after EOF")); err != nil {
		t.Fatal(err)
	}

	if err := guest.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	reply, err := io.ReadAll(client)
	if err != nil || string(reply) != "after EOF" {
		t.Fatalf("client reply = %q, err = %v", reply, err)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func testPeerReadClosed(t *testing.T) {
	t.Helper()

	t.Run("write half closed", func(t *testing.T) {
		t.Parallel()

		assertPeerReadClosed(t, false)
	})

	t.Run("fully closed", func(t *testing.T) {
		t.Parallel()

		assertPeerReadClosed(t, true)
	})
}

func assertPeerReadClosed(t *testing.T, fullyClose bool) {
	t.Helper()

	listener, err := net.ListenUnix(
		unixNetwork,
		&net.UnixAddr{Name: filepath.Join(shortSocketDir(t), "peer.sock"), Net: unixNetwork},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	client, err := net.DialUnix(unixNetwork, nil, listener.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	server, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()

	if fullyClose {
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
	} else if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if err := server.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	buffer := make([]byte, 1)

	count, err := server.Read(buffer)
	if count != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("Read() = %d, %v, want 0, EOF", count, err)
	}

	closed, err := peerReadClosed(server)
	if err != nil {
		t.Fatal(err)
	}

	if closed != fullyClose {
		t.Fatalf("peerReadClosed() = %t, want %t", closed, fullyClose)
	}
}
