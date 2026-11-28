package dockerproxy

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/hostclient"
	"github.com/albertsko/sbxr/internal/host/hostapi"
	"github.com/albertsko/sbxr/internal/host/network/publish"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestServeReconcilesPortsOnStartAndEventReconnect(t *testing.T) {
	t.Parallel()

	publisher := publish.New(publish.Options{
		DialGuest: func(context.Context, string, uint16) (net.Conn, error) {
			return nil, errors.New("guest dialing is not used")
		},
	})
	t.Cleanup(func() { _ = publisher.Close() })

	commitTestAdmission(t, publisher, "keep-request", "keep-container")
	commitTestAdmission(t, publisher, "stale-request", "stale-container")

	socketDir, err := os.MkdirTemp("", "sx-watch-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })

	hostSocket := filepath.Join(socketDir, "host.sock")
	hostServer, err := hostapi.New(hostapi.Options{
		SocketPath: hostSocket,
		Publisher:  publisher,
	})
	if err != nil {
		t.Fatal(err)
	}
	hostDone := make(chan error, 1)
	go func() {
		hostDone <- hostServer.Serve(t.Context())
	}()
	t.Cleanup(func() {
		if err := hostServer.Close(); err != nil {
			t.Error(err)
		}
		if err := <-hostDone; err != nil {
			t.Error(err)
		}
	})

	dockerSocket := filepath.Join(socketDir, "docker.sock")
	dockerListener, err := net.Listen("unix", dockerSocket)
	if err != nil {
		t.Fatal(err)
	}

	var requestsMu sync.Mutex
	containerLists := 0
	dockerServer := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			switch request.URL.Path {
			case "/containers/json":
				if request.URL.Query().Get("all") != "1" {
					http.Error(writer, "all containers were not requested", http.StatusBadRequest)
					return
				}

				requestsMu.Lock()
				containerLists++
				requestsMu.Unlock()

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
			return (&net.Dialer{}).DialContext(ctx, "unix", hostSocket)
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

	waitForContainerIDs(t, publisher, []string{"keep-container"})

	commitTestAdmission(t, publisher, "second-stale-request", "second-stale-container")
	waitForContainerIDs(t, publisher, []string{"keep-container"})

	requestsMu.Lock()
	gotContainerLists := containerLists
	requestsMu.Unlock()
	if gotContainerLists < 2 {
		t.Fatalf("Docker container list calls = %d, want at least startup and reconnect calls", gotContainerLists)
	}

	cancel()
	if err := <-proxyDone; err != nil {
		t.Fatal(err)
	}
}

func commitTestAdmission(
	t *testing.T,
	publisher *publish.Publisher,
	requestID, containerID string,
) {
	t.Helper()

	if _, err := publisher.Admit(t.Context(), requestID, []guestapi.PortRequest{{
		Protocol:          guestapi.PortProtocolTCP,
		ContainerPort:     8080,
		RequestedHostPort: 0,
	}}); err != nil {
		t.Fatal(err)
	}

	if err := publisher.Commit(requestID, containerID); err != nil {
		t.Fatal(err)
	}
}

func waitForContainerIDs(t *testing.T, publisher *publish.Publisher, want []string) {
	t.Helper()

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	for {
		active := publisher.Active()
		got := make([]string, 0, len(active))
		for _, binding := range active {
			got = append(got, binding.ContainerID)
		}
		slices.Sort(got)

		if slices.Equal(got, want) {
			return
		}

		select {
		case <-timer.C:
			t.Fatalf("active container IDs = %v, want %v", got, want)
		case <-ticker.C:
		}
	}
}
