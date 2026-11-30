//go:build vm

package guestproxytest

import (
	"errors"
	"io"
	"net"
	"path/filepath"
	"syscall"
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

// TCP linger zero produces a real read-side ECONNRESET on both Darwin and Linux.
func relayResetPair(t *testing.T) (*net.TCPConn, *net.TCPConn) {
	t.Helper()

	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	client, err := net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = client.Close() })

	if err := client.SetLinger(0); err != nil {
		t.Fatal(err)
	}

	relay, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = relay.Close() })

	for _, conn := range []*net.TCPConn{relay, client} {
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}

	return client, relay
}

type relayObservedRead struct {
	*net.TCPConn
	result chan error
}

func (c relayObservedRead) Read(p []byte) (int, error) {
	n, err := c.TCPConn.Read(p)
	if err != nil {
		c.result <- err
	}

	return n, err //nolint:wrapcheck // Observe the actual socket read error without changing its identity.
}

func TestDockerRelayRequestReset(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		owed bool
	}{{"after_delivery", false}, {"bytes_still_owed", true}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			client, downstream := relayResetPair(t)
			upstream, backend := relaySocketPair(t, "backend")
			read := make(chan error, 1)
			done := make(chan error, 1)

			go func() { done <- relayTestDockerConnections(relayObservedRead{downstream, read}, upstream) }()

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

			select {
			case err := <-read:
				if !errors.Is(err, syscall.ECONNRESET) {
					t.Fatalf("request read = %v, want ECONNRESET", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("relay did not observe request reset")
			}

			if test.owed {
				if _, err := io.WriteString(backend, "remaining bytes"); err != nil {
					t.Fatal(err)
				}
			}

			if err := backend.CloseWrite(); err != nil {
				t.Fatal(err)
			}

			err := <-done
			if (err != nil) != test.owed {
				t.Fatalf("response still owed=%t: %v", test.owed, err)
			}

			if test.owed && (errors.Is(err, errTestRelayRequestReset) ||
				!errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET)) {
				t.Fatalf("undeliverable suffix did not report a response copy failure: %v", err)
			}
		})
	}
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
