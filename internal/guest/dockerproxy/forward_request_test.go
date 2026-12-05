package dockerproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/hostclient"
)

func TestForwardRequestAfterUnixWriteHalfClose(t *testing.T) {
	t.Parallel()

	for _, keepReading := range []bool{true, false} {
		t.Run(fmt.Sprintf("keepReading=%t", keepReading), func(t *testing.T) {
			t.Parallel()

			//nolint:usetesting // Keep the Unix socket name below the platform limit.
			dir, err := os.MkdirTemp(
				"",
				"sbxr-eof-",
			)
			if err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() { _ = os.RemoveAll(dir) })

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			readEOF := make(chan struct{})
			started := make(chan struct{})
			release := make(chan struct{})
			result := make(chan error, 1)
			engine := serveForwardTestSocket(
				t,
				filepath.Join(dir, "engine"),
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					close(started)

					select {
					case <-release:
						_, _ = io.WriteString(w, "pull complete")

						result <- r.Context().Err()
					case <-r.Context().Done():
						result <- r.Context().Err()
					case <-ctx.Done():
					}
				}),
			)

			proxy, err := New(
				Options{
					DockerSocket: engine.String(),
					HostClient:   new(hostclient.Client),
					Logger:       slog.New(slog.DiscardHandler),
				},
			)
			if err != nil {
				t.Fatal(err)
			}

			t.Cleanup(proxy.transport.CloseIdleConnections)
			addr := serveForwardTestSocket(
				t,
				filepath.Join(dir, "proxy"),
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					stop := context.AfterFunc(r.Context(), func() { close(readEOF) })
					defer stop()

					proxy.ServeHTTP(w, r)
				}),
			)

			client, err := net.DialUnix(unixNetwork, nil, addr)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()

			deadline, _ := ctx.Deadline()
			if err := client.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}

			if _, err := io.WriteString(
				client,
				"POST /images/create?fromImage=image HTTP/1.1\r\nHost: docker\r\n"+
					"Content-Length: 0\r\nConnection: close\r\n\r\n",
			); err != nil {
				t.Fatal(err)
			}

			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("pull did not reach engine")
			}

			if err := client.CloseWrite(); err != nil {
				t.Fatal(err)
			}

			select {
			case <-readEOF:
			case <-ctx.Done():
				t.Fatal("net/http did not signal input EOF")
			}

			if keepReading {
				close(release)

				body, err := io.ReadAll(client)
				if err != nil || !strings.HasSuffix(string(body), "pull complete") {
					t.Fatalf("response after SHUT_WR = %q, err=%v", body, err)
				}
			} else if err := client.Close(); err != nil {
				t.Fatal(err)
			}

			select {
			case err := <-result:
				if (keepReading && err != nil) || (!keepReading && !errors.Is(err, context.Canceled)) {
					t.Fatalf("forwarding after client close: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("forwarding did not finish")
			}
		})
	}
}

func serveForwardTestSocket(t *testing.T, path string, handler http.Handler) *net.UnixAddr {
	t.Helper()

	listener, err := net.ListenUnix(unixNetwork, &net.UnixAddr{Net: unixNetwork, Name: path})
	if err != nil {
		t.Fatal(err)
	}

	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: handler, ConnContext: withClientConnection}
	go func() { _ = server.Serve(listener) }()

	t.Cleanup(func() { _ = server.Close() })

	return listener.Addr().(*net.UnixAddr)
}
