package docker_test

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

func TestDockerRelay(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	dockerfile, err := buildDockerfile()
	if err != nil {
		t.Fatal(err)
	}

	ref, closeRegistry := fixture.UpstreamImage(t, "SBXR_E2E_DOCKER", func(config *v1.Config) {
		config.Entrypoint = []string{"/bin/sh", "-c"}
		config.Cmd = []string{
			"set -e; mount -t tmpfs tmpfs /run; " +
				"while ! test -f /start-docker; do sleep 0.1; done; " +
				"exec dockerd --host=unix:///var/run/docker.sock --storage-driver=vfs " +
				"--iptables=false --ip6tables=false --bridge=none",
		}
	})
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "docker", "--image", ref, "--disk-gib", "4", "--memory-mib", "1024")
	host.StopOnCleanup(t, "docker")
	host.MustRun(t, "vm", "start", "docker")
	line := host.MustRun(t, "env", "docker")
	command := exec.CommandContext(t.Context(), "sh", "-c", line+`printf '%s' "$DOCKER_HOST"`)

	output, err := command.Output()
	if err != nil {
		t.Fatalf("evaluate env shell line: %v", err)
	}

	socket, ok := strings.CutPrefix(string(output), "unix://")
	if !ok || socket == "" {
		t.Fatalf("env did not select a Unix Docker endpoint: %q", output)
	}

	info, err := os.Stat(socket)
	if err != nil {
		t.Fatalf("Docker listener not ready: %v", err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Fatalf("Docker socket mode: %v", info.Mode())
	}

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	data, readErr := io.ReadAll(conn)
	_ = conn.Close()

	if readErr != nil || len(data) != 0 {
		t.Fatalf("missing socket must close with EOF and no bytes: %q, error: %v", data, readErr)
	}

	console, err := os.ReadFile(filepath.Join(host.State, "vms", "docker", "console.log"))
	if err != nil || !strings.Contains(string(console), "Docker relay:") ||
		!strings.Contains(string(console), "docker.sock") {
		t.Fatalf("missing socket diagnostic: %v %s", err, console)
	}

	if output := host.MustRun(
		t,
		"vm",
		"ls",
		"--json",
	); !strings.Contains(output, `"docker_error":`) ||
		!strings.Contains(output, "docker.sock") {
		t.Fatalf("missing public Docker diagnostic: %s", output)
	}

	host.MustRun(t, "vm", "exec", "docker", "--", "touch", "/start-docker")
	fixture.WaitDocker(t, host, "docker", socket)

	console, err = os.ReadFile(filepath.Join(host.State, "vms", "docker", "console.log"))
	if err != nil || !strings.Contains(string(console), "resolve workload Docker socket") {
		t.Fatalf("guest output erased the missing-socket diagnostic: %v", err)
	}

	if output := host.MustRun(t, "vm", "ls", "--json"); strings.Contains(output, `"docker_error":`) {
		t.Fatalf("stale Docker diagnostic: %s", output)
	}

	build := t.TempDir()

	if err := os.WriteFile(filepath.Join(build, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatal(err)
	}

	fixture.MustDocker(t, socket, nil, "build", "--network=none", "-t", "relay-test", build)

	if output := fixture.MustDocker(
		t,
		socket,
		nil,
		"run",
		"--rm",
		"--network=none",
		"relay-test",
		"cat",
		"/built",
	); output != "built" {
		t.Fatalf("nested build: %q", output)
	}

	if output := fixture.MustDocker(
		t,
		socket,
		[]byte("input\n"),
		"run",
		"--rm",
		"--network=none",
		"-i",
		"relay-test",
		"sh",
		"-c",
		"cat; echo AFTER_EOF",
	); output != "input\nAFTER_EOF\n" {
		t.Fatalf("half-close output: %q", output)
	}

	t.Log("exact half-close terminal line: AFTER_EOF")
	fixture.MustDocker(
		t,
		socket,
		nil,
		"run",
		"--rm",
		"--network=none",
		"-v",
		"saved:/data",
		"relay-test",
		"sh",
		"-c",
		"printf persistent > /data/value",
	)
	host.MustRun(t, "vm", "stop", "docker")

	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Docker socket remains after stop: %v", err)
	}

	if conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket); err == nil {
		_ = conn.Close()

		t.Fatal("stopped VM accepted Docker dial")
	}

	if output := host.MustRun(t, "vm", "ls"); !strings.Contains(output, "stopped") {
		t.Fatalf("Docker dial started VM: %s", output)
	}

	host.MustRun(t, "vm", "start", "docker")
	fixture.WaitDocker(t, host, "docker", socket)

	if output := fixture.MustDocker(
		t,
		socket,
		nil,
		"run",
		"--rm",
		"--network=none",
		"-v",
		"saved:/data",
		"relay-test",
		"cat",
		"/data/value",
	); output != "persistent" {
		t.Fatalf("named volume after restart: %q", output)
	}

	host.MustRun(t, "vm", "stop", "docker")
}

func buildDockerfile() (string, error) {
	if os.Getenv("SBXR_E2E_ALPINE") == "" {
		return "", errors.New("missing fixture input SBXR_E2E_ALPINE; run with mise exec")
	}

	return "FROM " + os.Getenv("SBXR_E2E_ALPINE") + "\nRUN printf built > /built\n", nil
}

func TestDockerBaseImageRequired(t *testing.T) {
	t.Setenv("SBXR_E2E_ALPINE", "")

	_, err := buildDockerfile()
	if err == nil || !strings.Contains(err.Error(), "SBXR_E2E_ALPINE") {
		t.Fatalf("missing fixture input was not diagnosed: %v", err)
	}
}

func TestDockerDisconnect(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.DockerSocketImage(t)
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "docker", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "docker")
	host.MustRun(t, "vm", "start", "docker")
	socket := fixture.DockerSocket(host, "docker")
	waitDockerMarker(t, host, "/listening", "ready")

	first, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	_ = first.SetDeadline(time.Now().Add(5 * time.Second))
	if err := first.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}

	response := make([]byte, len("AFTER_EOF"))
	if _, err := io.ReadFull(first, response); err != nil || string(response) != "AFTER_EOF" {
		t.Fatalf("half-close response: %q %v", response, err)
	}

	_ = first.Close()

	waitDockerMarker(t, host, "/disconnected-0", "closed")

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	waitDockerMarker(t, host, "/accepted-1", "ready")

	written := make(chan error, 1)

	go func() { _, err := io.WriteString(conn, strings.Repeat("x", 16<<20)); written <- err }()

	select {
	case err := <-written:
		t.Fatalf("fixture did not create blocked input: %v", err)
	case <-time.After(500 * time.Millisecond):
	}

	_ = conn.Close()

	select {
	case <-written:
	case <-time.After(time.Second):
		t.Fatal("client writer remained blocked after close")
	}

	waitDockerMarker(t, host, "/disconnected-1", "closed")
	host.MustRun(t, "vm", "stop", "docker")
}

func waitDockerMarker(t *testing.T, host fixture.VM, path, want string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		output, err := host.Command(t, "vm", "exec", "docker", "--", "/docker-probe", "read", path)
		if err == nil && output == want {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("backend marker %s: %q %v", path, output, err)
		}

		time.Sleep(50 * time.Millisecond)
	}
}
