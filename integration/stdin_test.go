package integration_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

func interactiveRun(ctx context.Context, args ...string) *exec.Cmd {
	run := []string{"run", "--rm", "--runtime", "sbxr"}
	if endpoint := os.Getenv("DOCKER_HOST"); endpoint != "" {
		run = append([]string{"--host", endpoint}, run...)
	}
	return exec.CommandContext(ctx, "docker", append(run, args...)...)
}

func TestDockerInteractiveTerminal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	master, terminal, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer terminal.Close()

	cmd := interactiveRun(ctx, "-it", "busybox:1.37",
		"sh", "-ec", `test -t 0; test -t 1; read -r word; echo "received-$word"`)
	cmd.Stdin = terminal
	if _, err := master.WriteString("hello\n"); err != nil {
		t.Fatal(err)
	}

	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "received-hello") {
		t.Fatalf("interactive shell: %v, output %q", err, out)
	}
}

func TestDockerStdinEOF(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	payload := bytes.Repeat([]byte("input\n"), 65536)
	cmd := interactiveRun(ctx, "-i", "busybox:1.37", "cat")
	cmd.Stdin = bytes.NewReader(payload)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, payload) {
		t.Fatalf("stdin round trip changed the payload: sent %d bytes, received %d", len(payload), len(out))
	}
}
