package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http/httputil"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
)

func connectDocker(ctx context.Context, t *testing.T) (*net.UnixConn, net.Conn) {
	t.Helper()

	// Keep the socket path below Darwin's Unix address limit.
	dir, err := os.MkdirTemp("", "d")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	path := filepath.Join(dir, "d")
	guests := make(chan net.Conn, 1)

	if err := Docker(ctx, path, guests); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private socket: %v, %v", info, err)
	}

	owner, guest := net.Pipe()

	t.Cleanup(func() { _ = guest.Close() })

	guests <- owner

	client, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = client.Close() })

	deadline := time.Now().Add(5 * time.Second)
	_ = client.SetDeadline(deadline)
	_ = guest.SetDeadline(deadline)

	var req proto.Request
	if err := json.NewDecoder(guest).Decode(&req); err != nil || req.Op != "docker" {
		t.Fatalf("request: %+v, %v", req, err)
	}

	return client, guest
}

func TestDockerDuplex(t *testing.T) {
	t.Parallel()

	client, guest := connectDocker(t.Context(), t)

	// Deliver the first chunk in the same read as the handshake.
	if _, err := io.WriteString(guest, "{}\n2\r\nok\r\n"); err != nil {
		t.Fatal(err)
	}

	var greeting [2]byte
	if _, err := io.ReadFull(client, greeting[:]); err != nil || string(greeting[:]) != "ok" {
		t.Fatalf("greeting: %q, %v", greeting, err)
	}

	payload := bytes.Repeat([]byte{0, 255, '\n', '\r'}, 1<<16)
	sent := make(chan error, 1)

	go func() {
		_, err := client.Write(payload)
		if err == nil {
			err = client.CloseWrite()
		}

		sent <- err
	}()

	got, err := io.ReadAll(httputil.NewChunkedReader(guest))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("input: %d bytes, %v", len(got), err)
	}

	if err := <-sent; err != nil {
		t.Fatal(err)
	}

	if _, err := io.WriteString(guest, "4\r\ndone\r\n0\r\n"); err != nil {
		t.Fatal(err)
	}

	reply, err := io.ReadAll(client)
	if err != nil || string(reply) != "done" {
		t.Fatalf("reply after EOF: %q, %v", reply, err)
	}
}

func TestDockerOutputEOF(t *testing.T) {
	t.Parallel()

	client, guest := connectDocker(t.Context(), t)
	if _, err := io.WriteString(guest, "{}\n0\r\n"); err != nil {
		t.Fatal(err)
	}

	if got, err := io.ReadAll(client); err != nil || len(got) != 0 {
		t.Fatalf("output EOF: %q, %v", got, err)
	}

	if _, err := io.WriteString(client, "tail"); err != nil {
		t.Fatal(err)
	}

	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	got, err := io.ReadAll(httputil.NewChunkedReader(guest))
	if err != nil || string(got) != "tail" {
		t.Fatalf("input after output EOF: %q, %v", got, err)
	}
}

func TestDockerUnavailable(t *testing.T) {
	t.Parallel()

	client, guest := connectDocker(t.Context(), t)
	if _, err := io.WriteString(guest, "{\"error\":\"missing socket\"}\n"); err != nil {
		t.Fatal(err)
	}

	if got, err := io.ReadAll(client); err != nil || len(got) != 0 {
		t.Fatalf("unavailable service: %q, %v", got, err)
	}
}

func TestDockerStop(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	client, guest := connectDocker(ctx, t)

	cancel()

	for _, conn := range []net.Conn{guest, client} {
		if _, err := io.ReadAll(conn); err != nil {
			t.Fatal(err)
		}
	}
}
