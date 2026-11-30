package daemon

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
)

func TestDockerLegacyGuestReceivesHTTP(t *testing.T) {
	t.Parallel()
	client, guest := dialReadyDocker(t, false)

	if _, err := io.WriteString(client, "GET /_ping HTTP/1.1\r\nHost: docker\r\n\r\n"); err != nil {
		t.Fatal(err)
	}

	req, err := http.ReadRequest(bufio.NewReader(guest))
	if err != nil {
		t.Fatalf("legacy Docker HTTP parser: %v", err)
	}
	defer func() { _ = req.Body.Close() }()

	if req.Method != http.MethodGet || req.URL.Path != "/_ping" {
		t.Fatalf("legacy Docker request = %s %s", req.Method, req.URL.Path)
	}
}

func TestDockerNegotiatedGuestReceivesEOF(t *testing.T) {
	t.Parallel()
	client, guest := dialReadyDocker(t, true)

	writer, ok := client.(interface{ CloseWrite() error })
	if !ok {
		t.Fatal("Docker stream does not support CloseWrite")
	}

	if err := writer.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	var frame [3]byte
	if _, err := io.ReadFull(guest, frame[:]); err != nil {
		t.Fatal(err)
	}

	if frame != [3]byte{} {
		t.Fatalf("Docker EOF frame = %x", frame)
	}
}

func dialReadyDocker(t *testing.T, framed bool) (net.Conn, net.Conn) {
	t.Helper()
	actor := newReadinessHost(t)
	actor.dockerInputFrames = framed
	actor.daemon = newUnservedTestDaemon(t)
	actor.ready.Store(true)

	if err := os.MkdirAll(actor.daemon.vmRuntimeDir(actor.name), 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", actor.guestDockerSocket())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	dial, release := actor.reserveDocker()
	if release == nil {
		t.Fatal("ready guest refused Docker reservation")
	}

	t.Cleanup(release)

	client, err := dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = client.Close() })

	guest, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = guest.Close() })

	return client, guest
}
