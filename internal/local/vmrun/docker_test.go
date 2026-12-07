package vmrun

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto"

	"github.com/albertsko/sbxr/internal/guest/agent"
)

func TestDockerMissingWorkloadSocket(t *testing.T) {
	t.Parallel()
	//nolint:usetesting // macOS Unix socket paths require a short directory.
	dir, err := os.MkdirTemp("/tmp", "docker-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", filepath.Join(dir, "agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	server := agent.New(agent.DefaultConfig())
	go func() { _ = server.Serve(ctx, listener) }()

	console := filepath.Join(dir, "console.log")
	if err := os.WriteFile(console, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	state := &hostControl{status: proto.Status{State: vmStarting}}

	closeRelay, err := startDocker(ctx, dir, console, state.recordDocker)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRelay()

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "docker.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(time.Second))

	data, _ := io.ReadAll(conn)
	if len(data) != 0 {
		t.Fatalf("injected Docker bytes: %q", data)
	}

	log, _ := os.ReadFile(console)
	if !strings.Contains(string(log), "Docker relay: workload unavailable") {
		t.Fatalf("missing socket diagnostic: %s", log)
	}

	response := httptest.NewRecorder()
	state.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil))

	if !strings.Contains(response.Body.String(), `"docker_error":"workload unavailable"`) {
		t.Fatalf("missing public Docker diagnostic: %s", response.Body.String())
	}
}

func TestDockerSocketRemovedOnStop(t *testing.T) {
	t.Parallel()
	//nolint:usetesting // macOS Unix socket paths require a short directory.
	dir, err := os.MkdirTemp("/tmp", "docker-stop-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	closeRelay, err := startDocker(t.Context(), dir, filepath.Join(dir, "console.log"), nil)
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(dir, "docker.sock"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode: %v %v", info, err)
	}

	closeRelay()

	if _, err := os.Lstat(filepath.Join(dir, "docker.sock")); !os.IsNotExist(err) {
		t.Fatalf("stopped relay retained socket: %v", err)
	}

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", filepath.Join(dir, "docker.sock"))
	if err == nil {
		_ = conn.Close()

		t.Fatal("stopped relay accepted connection")
	}
}
