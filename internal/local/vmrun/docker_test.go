package vmrun

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/dockerstream"
	"golang.org/x/sys/unix"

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

	data, readErr := io.ReadAll(conn)
	if readErr != nil || len(data) != 0 {
		t.Fatalf("missing socket must close with EOF and no bytes: %q, error: %v", data, readErr)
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

func TestDockerClientDisconnectClosesBothHops(t *testing.T) {
	t.Parallel()
	client, host := dockerPair(t)
	transport, guest := dockerPair(t)
	backend, daemon := dockerPair(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	guestCtx, cancelGuest := context.WithCancel(t.Context())
	defer cancelGuest()

	guestDone := make(chan struct{})
	go func() { defer close(guestDone); _ = dockerstream.RelayGuest(guestCtx, guest, backend) }()

	disconnected := make(chan struct{})

	hostDone := make(chan struct{})
	go func() {
		defer close(hostDone)

		relayDocker(ctx, host, transport, func() { close(disconnected); cancelGuest() })
	}()

	defer func() { cancel(); cancelGuest(); <-hostDone; <-guestDone }()

	_, err := client.Write([]byte("request"))
	if err != nil {
		t.Fatal(err)
	}

	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	input, err := io.ReadAll(daemon)
	if err != nil || string(input) != "request" {
		t.Fatalf("backend input: %q %v", input, err)
	}
	// A write half-close must leave the response direction and guest session alive.
	select {
	case <-hostDone:
		t.Fatal("host ended on input half-close")
	case <-guestDone:
		t.Fatal("guest ended on input half-close")
	case <-time.After(300 * time.Millisecond):
	}

	_, err = daemon.Write([]byte("AFTER_EOF"))
	if err != nil {
		t.Fatal(err)
	}

	data := make([]byte, len("AFTER_EOF"))
	if _, err := io.ReadFull(client, data); err != nil || string(data) != "AFTER_EOF" {
		t.Fatalf("response after half-close: %q %v", data, err)
	}

	_ = client.Close()

	select {
	case <-hostDone:
	case <-time.After(time.Second):
		select {
		case <-disconnected:
			t.Fatal("disconnect observed but host relay did not finish")
		default:
			t.Fatal("full client close was not observed")
		}
	}

	select {
	case <-guestDone:
	case <-time.After(time.Second):
		t.Fatal("guest hop retained silent backend")
	}
}

func dockerPair(t *testing.T, afterCreate ...func()) (*net.UnixConn, *net.UnixConn) {
	t.Helper()

	// A concurrent test can fork before net.FileConn duplicates and closes these descriptors.
	syscall.ForkLock.RLock()

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}

	syscall.ForkLock.RUnlock()

	if err != nil {
		t.Fatal(err)
	}

	for _, callback := range afterCreate {
		callback()
	}

	connections := make([]*net.UnixConn, 0, 2)

	for _, fd := range fds {
		file := os.NewFile(uintptr(fd), "docker")
		conn, err := net.FileConn(file)
		_ = file.Close()

		if err != nil {
			t.Fatal(err)
		}

		socket, ok := conn.(*net.UnixConn)
		if !ok {
			t.Fatal("not a Unix connection")
		}

		t.Cleanup(func() { _ = socket.Close() })

		_ = socket.SetDeadline(time.Now().Add(5 * time.Second))
		connections = append(connections, socket)
	}

	return connections[0], connections[1]
}

func TestDockerPairDoesNotLeakToChild(t *testing.T) {
	t.Parallel()
	child := exec.CommandContext(t.Context(), "/bin/cat")

	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = input.Close(); _ = child.Wait() })

	client, host := dockerPair(t, func() {
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
	})
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}

	observed := make(chan struct{})

	stop := watchDockerDisconnect(t.Context(), host, host, func() { close(observed) })
	defer stop()

	select {
	case <-observed:
	case <-time.After(time.Second):
		t.Fatal("child inherited temporary socket descriptor and hid client disconnect")
	}
}
