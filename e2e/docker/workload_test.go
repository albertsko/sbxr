package docker_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
)

func evalDockerSocket(t *testing.T, line string) string {
	t.Helper()

	command := exec.CommandContext(t.Context(), "sh", "-c", line+`printf '%s' "$DOCKER_HOST"`)

	output, err := command.Output()
	if err != nil {
		t.Fatalf("evaluate env shell line: %v", err)
	}

	socket, ok := strings.CutPrefix(string(output), "unix://")
	if !ok || socket == "" {
		t.Fatalf("env did not select a Unix Docker endpoint: %q", output)
	}

	return socket
}

func assertNestedDockerWorkload(t *testing.T, socket, tag, dockerfile string) {
	t.Helper()

	build := t.TempDir()
	if err := os.WriteFile(filepath.Join(build, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatal(err)
	}

	fixture.MustDocker(t, socket, nil, "build", "--network=none", "-t", tag, build)

	if output := fixture.MustDocker(t, socket, nil,
		"run", "--rm", "--network=none", tag, "cat", "/built"); output != "built" {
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
		tag,
		"sh",
		"-c",
		"cat; echo AFTER_EOF",
	); output != "input\nAFTER_EOF\n" {
		t.Fatalf("half-close output: %q", output)
	}
}
