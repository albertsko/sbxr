package dockerproxy

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/hostclient"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestServeReconcilesPortsOnStartAndEventReconnect(t *testing.T) {
	t.Parallel()

	hostListener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = hostListener.Close() })

	reconciled := make(chan []string, 2)
	hostDone := make(chan error, 1)

	go serveReconciles(hostListener, reconciled, hostDone, 2)

	socketDir, err := os.MkdirTemp("", "sx-watch-") //nolint:usetesting // t.TempDir can exceed the Unix socket limit.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })

	dockerSocket := filepath.Join(socketDir, "docker.sock")

	dockerListener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", dockerSocket)
	if err != nil {
		t.Fatal(err)
	}

	dockerServer := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			switch request.URL.Path {
			case "/containers/json":
				if request.URL.Query().Get("all") != "1" {
					http.Error(writer, "all containers were not requested", http.StatusBadRequest)

					return
				}

				writer.Header().Set("Content-Type", "application/json")
				_, _ = writer.Write([]byte(`[{"Id":"keep-container"}]`))
			case "/events":
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(http.StatusOK)
			default:
				http.NotFound(writer, request)
			}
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

	client := hostclient.New(hostclient.Options{
		Dial: func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", hostListener.Addr().String())
		},
	})

	proxy, err := New(Options{
		DockerSocket: dockerSocket,
		HostClient:   client,
		Logger:       slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	proxyListener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	proxyDone := make(chan error, 1)

	go func() {
		proxyDone <- proxy.Serve(ctx, proxyListener)
	}()

	for range 2 {
		select {
		case containerIDs := <-reconciled:
			if !slices.Equal(containerIDs, []string{"keep-container"}) {
				t.Fatalf("reconciled container IDs = %v, want keep-container", containerIDs)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for port reconciliation")
		}
	}

	cancel()

	if err := <-proxyDone; err != nil {
		t.Fatal(err)
	}

	if err := <-hostDone; err != nil {
		t.Fatal(err)
	}
}

func serveReconciles(
	listener net.Listener,
	reconciled chan<- []string,
	done chan<- error,
	count int,
) {
	for range count {
		connection, err := listener.Accept()
		if err != nil {
			done <- err

			return
		}

		var request guestapi.Request
		if err := guestapi.ReadFrame(connection, &request); err != nil {
			_ = connection.Close()

			done <- err

			return
		}

		if request.Method != guestapi.MethodPortsReconcile {
			_ = connection.Close()

			done <- fmt.Errorf("method = %q, want %q", request.Method, guestapi.MethodPortsReconcile)

			return
		}

		var params guestapi.PortsReconcileRequest
		if err := json.Unmarshal(request.Params, &params); err != nil {
			_ = connection.Close()

			done <- fmt.Errorf("decode reconcile request: %w", err)

			return
		}

		result, err := json.Marshal(guestapi.PortsReconcileResponse{})
		if err != nil {
			_ = connection.Close()

			done <- fmt.Errorf("encode reconcile response: %w", err)

			return
		}

		if err := guestapi.WriteFrame(connection, guestapi.Response{
			ID:     request.ID,
			Result: jsontext.Value(result),
		}); err != nil {
			_ = connection.Close()

			done <- err

			return
		}

		if err := connection.Close(); err != nil {
			done <- err

			return
		}

		reconciled <- params.ContainerIDs
	}

	done <- nil
}
