package dockerproxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/hostclient"
)

func TestFullClientDisconnectCancelsStreamedUpstreamRequests(t *testing.T) {
	t.Parallel()

	socketDir, err := os.MkdirTemp("", "sbxr-stream-") //nolint:usetesting // t.TempDir can exceed the Unix socket limit.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })

	dockerSocket := filepath.Join(socketDir, "docker.sock")

	dockerListener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", dockerSocket)
	if err != nil {
		t.Fatal(err)
	}

	canceled := make(chan string, 2)
	dockerServer := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.WriteHeader(http.StatusOK)
			_, _ = writer.Write([]byte("stream-ready"))

			if err := http.NewResponseController(writer).Flush(); err != nil {
				return
			}

			<-request.Context().Done()

			canceled <- request.URL.Path
		}),
	}

	dockerDone := make(chan error, 1)

	go func() {
		dockerDone <- dockerServer.Serve(dockerListener)
	}()

	t.Cleanup(func() {
		if err := dockerServer.Close(); err != nil {
			t.Error(err)
		}

		if err := <-dockerDone; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})

	host := hostclient.New(hostclient.Options{
		Dial: func(context.Context) (net.Conn, error) {
			return nil, errors.New("unexpected host API call")
		},
	})

	proxy, err := New(Options{
		DockerSocket: dockerSocket,
		HostClient:   host,
		Logger:       slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)

	for _, path := range []string{"/containers/example/logs?follow=1", "/events"} {
		disconnectHTTPStream(t, server.Listener.Addr().String(), path)
	}

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()

	got := make(map[string]bool, 2)
	for len(got) != 2 {
		select {
		case path := <-canceled:
			got[path] = true
		case <-timer.C:
			t.Fatalf("upstream cancellations = %v, want logs and events", got)
		}
	}

	if !got["/containers/example/logs"] || !got["/events"] {
		t.Fatalf("upstream cancellations = %v, want logs and events", got)
	}
}

func disconnectHTTPStream(t *testing.T, address, path string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	connection, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		t.Fatal(err)
	}

	if deadline, ok := ctx.Deadline(); ok {
		if err := connection.SetDeadline(deadline); err != nil {
			_ = connection.Close()

			t.Fatal(err)
		}
	}

	if _, err := fmt.Fprintf(connection, "GET %s HTTP/1.1\r\nHost: docker\r\n\r\n", path); err != nil {
		_ = connection.Close()

		t.Fatal(err)
	}

	response, err := http.ReadResponse(bufio.NewReader(connection), nil)
	if err != nil {
		_ = connection.Close()

		t.Fatal(err)
	}

	var first [1]byte
	if _, err := io.ReadFull(response.Body, first[:]); err != nil {
		_ = connection.Close()
		_ = response.Body.Close()

		t.Fatal(err)
	}

	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}

	_ = response.Body.Close()
}
