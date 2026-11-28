package dockerapi

import (
	"errors"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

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
