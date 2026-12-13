package e2e

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestOwnerSIGTERM(t *testing.T) {
	t.Parallel()

	const name = "shutdown"

	cli := lifecycle(t, name)

	// Signal only our child, without relying on the daemon to request a stop.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, cli.binary, "_owner", name)
	cmd.Env, cmd.Stdin, cmd.Stderr = cli.env, strings.NewReader("{}"), os.Stderr

	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	const ready = "ready\n"

	if line, err := bufio.NewReader(pipe).ReadString('\n'); err != nil || line != ready {
		logBootFailure(t, cli.root, name)
		t.Fatalf("owner readiness: %q, %v", line, err)
	}

	cli.probe(t, name, "persisted", "persisted")

	start := time.Now()

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	if err := cmd.Wait(); err != nil || time.Since(start) >= 15*time.Second {
		logBootFailure(t, cli.root, name)
		t.Fatalf("expected clean poweroff before the force timeout, got %v after %v", err, time.Since(start))
	}

	cli.run(t, 0, "start", name)
	cli.probe(t, name, "persisted")
	cli.run(t, 0, "stop", name)
}
