//go:build vm

package guestproxytest

import (
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func relaySocketPair(t *testing.T, name string) (*net.UnixConn, *net.UnixConn) {
	t.Helper()

	addr := &net.UnixAddr{Name: filepath.Join(shortVMDirectory(t), name), Net: "unix"}

	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	client, err := net.DialUnix("unix", nil, addr)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = client.Close() })

	server, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = server.Close() })

	for _, conn := range []*net.UnixConn{client, server} {
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}

	return client, server
}

func TestDockerRelayResponseClose(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		owed bool
	}{{"after_delivery", false}, {"bytes_still_owed", true}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client, downstream := relaySocketPair(t, "client")
			upstream, backend := relaySocketPair(t, "backend")
			result := make(chan testRelayResult, 1)

			go copyTestDockerStream(result, "mapped socket to client", downstream, upstream, true)

			if _, err := io.WriteString(backend, "OK"); err != nil {
				t.Fatal(err)
			}

			var body [2]byte
			if _, err := io.ReadFull(client, body[:]); err != nil || string(body[:]) != "OK" {
				t.Fatalf("response: %q, %v", body, err)
			}

			if err := client.Close(); err != nil {
				t.Fatal(err)
			}

			if test.owed {
				if _, err := io.WriteString(backend, "remaining bytes"); err != nil {
					t.Fatal(err)
				}
			}

			if err := backend.CloseWrite(); err != nil {
				t.Fatal(err)
			}

			if err := (<-result).err; (err != nil) != test.owed {
				t.Fatalf("response still owed=%t: %v", test.owed, err)
			}
		})
	}
}
