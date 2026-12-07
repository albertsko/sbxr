package fixture

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// DockerSocket returns the host relay socket for a fixture VM.
func DockerSocket(host VM, name string) string {
	for _, value := range host.Env {
		if runtime.GOOS == "darwin" && strings.HasPrefix(value, "HOME=") {
			return filepath.Join(strings.TrimPrefix(value, "HOME="), ".sbxr", "run", "vms", name, "docker.sock")
		}

		if runtime.GOOS == linuxOS && strings.HasPrefix(value, "XDG_RUNTIME_DIR=") {
			return filepath.Join(strings.TrimPrefix(value, "XDG_RUNTIME_DIR="), "sbxr", "vms", name, "docker.sock")
		}
	}

	return ""
}

// DockerCommand runs Docker through the host relay with optional binary stdin.
func DockerCommand(t *testing.T, socket string, input []byte, args ...string) (string, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	command := exec.CommandContext(ctx, "docker", args...)
	environment := []string{}

	for _, item := range os.Environ() {
		if strings.HasPrefix(item, "DOCKER_") {
			continue
		}

		environment = append(environment, item)
	}

	environment = append(environment, "DOCKER_HOST=unix://"+socket)
	command.Env = environment
	command.Stdin = bytes.NewReader(input)
	output, err := command.CombinedOutput()

	return string(output), err
}

// MustDocker requires a successful Docker command through the host relay.
func MustDocker(t *testing.T, socket string, input []byte, args ...string) string {
	t.Helper()

	output, err := DockerCommand(t, socket, input, args...)
	if err != nil {
		t.Fatalf("docker %v: %v %s", args, err, output)
	}

	return output
}

// WaitDocker waits for dockerd and includes the VM console on failure.
func WaitDocker(t *testing.T, host VM, name, socket string) {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)

	for {
		output, err := DockerCommand(t, socket, nil, "info")
		if err == nil {
			return
		}

		if time.Now().After(deadline) {
			console, _ := os.ReadFile(filepath.Join(host.State, "vms", name, "console.log"))
			t.Fatalf("dockerd readiness: %v %s console=%s", err, output, console)
		}

		time.Sleep(100 * time.Millisecond)
	}
}
