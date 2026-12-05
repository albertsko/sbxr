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
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/hostclient"
)

func TestFullClientDisconnectCancelsStreamedUpstreamRequests(t *testing.T) {
	t.Parallel()

	//nolint:usetesting // t.TempDir can exceed the Unix socket limit.
	socketDir, err := os.MkdirTemp(
		"",
		"sbxr-stream-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })

	dockerSocket := filepath.Join(socketDir, "docker.sock")

	dockerListener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", dockerSocket)
	if err != nil {
		t.Fatal(err)
	}

	canceled := make(chan string, 5)
	waiting := make(chan struct{})
	dockerServer := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			if request.URL.Query().Get("fromImage") == "terminal" {
				_, _ = io.WriteString(writer, request.URL.Query().Get("record"))

				return
			}

			if request.URL.Query().Get("fromImage") == "waiting" {
				close(waiting)
				<-request.Context().Done()

				canceled <- request.URL.RequestURI()

				return
			}

			writer.WriteHeader(http.StatusOK)
			_, _ = writer.Write([]byte("{\"status\":\"transfer in progress\"}\n"))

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

	if err := proxy.activity.beginAdmission(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	proxy.activity.feedState(true)

	finished := make(chan struct{}, 5)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { finished <- struct{}{} }()

		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	const waitingPull = "/images/create?fromImage=waiting"
	if _, err := fmt.Fprintf(
		conn,
		"POST %s HTTP/1.1\r\nHost: docker\r\nContent-Length: 0\r\n\r\n",
		waitingPull,
	); err != nil {
		t.Fatal(err)
	}

	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("no pull request reached the engine")
	}

	if a := proxy.activity.finishInventory(proxy.activity.snapshot()); !a.Complete || a.Counts.Connections != 1 {
		t.Fatalf("pull before engine headers should be active: %+v", a)
	}

	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	for _, req := range []struct{ method, target string }{
		{http.MethodGet, "/containers/example/logs?follow=1"},
		{http.MethodGet, "/events"},
		{http.MethodPost, "/images/create?fromImage=example&tag=latest"},
		{http.MethodPost, "/images/example/push?tag=latest"},
	} {
		disconnectHTTPStream(t, server.Listener.Addr().String(), req.method, req.target)
	}

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()

	got := make(map[string]bool, 5)
	for len(got) != 5 {
		select {
		case path := <-canceled:
			got[path] = true
		case <-timer.C:
			t.Fatalf("upstream cancellations = %v, want logs, events, pull and push", got)
		}
	}

	if !got["/containers/example/logs"] || !got["/events"] || !got["/images/create"] || !got["/images/example/push"] ||
		!got[waitingPull] {
		t.Fatalf("unexpected upstream cancellations: %v", got)
	}

	for range 5 {
		select {
		case <-finished:
		case <-ctx.Done():
			t.Fatal("proxy did not finish a disconnected request")
		}
	}

	if a := proxy.activity.finishInventory(proxy.activity.snapshot()); !a.Complete || a.Counts.Connections != 0 {
		t.Fatalf("closed transfer remained busy or tainted the boot: %+v", a)
	}

	for _, record := range []string{
		`{"status":"up to date"}`,
		`{"error":"not found","errorDetail":{"message":"not found"}}`,
	} {
		before := proxy.activity.snapshot()
		writer := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			"/images/create?fromImage=terminal&record="+url.QueryEscape(record),
			nil,
		)
		proxy.ServeHTTP(writer, request)

		after := proxy.activity.finishInventory(proxy.activity.snapshot())
		if writer.Code != http.StatusOK || writer.Body.String() != record || !after.Complete ||
			after.Counts.Connections != 0 || after.Sequence != before.Sequence+2 {
			t.Fatalf(
				"completed pull record %q: response %d %q; activity %+v",
				record,
				writer.Code,
				writer.Body.String(),
				after,
			)
		}
	}
}

func disconnectHTTPStream(t *testing.T, address, method, path string) {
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

	if _, err := fmt.Fprintf(connection, "%s %s HTTP/1.1\r\nHost: docker\r\n\r\n", method, path); err != nil {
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
