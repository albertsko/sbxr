package e2e

import (
	"context"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/daemon"
	host "github.com/albertsko/sbxr/internal/host/runtime"
)

func TestDaemonRecoveryPreservesOwner(t *testing.T) {
	t.Parallel()

	const name = "recovery"

	cli := lifecycle(t, name)
	cmd, dir := launchDaemon(t, cli, name)
	cli.run(t, 0, "start", name)
	cli.probe(t, name, "before", "before")

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}

	_ = cmd.Wait()

	cli.probe(t, name, "before")
	waitForDaemon(t, dir)
	cli.probe(t, name, "before")
	cli.run(t, 0, "doctor", jsonFlag)
	cli.run(t, 0, "stop", name)
}

func TestDaemonShutdown(t *testing.T) {
	t.Parallel()

	names := []string{"left", "right"}
	cli := lifecycle(t, names...)
	cmd, _ := launchDaemon(t, cli, names[0])

	for _, name := range names {
		cli.run(t, 0, "start", name)
		cli.probe(t, name, name, name)
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}

	for _, name := range names {
		cli.run(t, 1, execCommand, name, "--", probePath)
		cli.run(t, 0, "start", name)
		cli.probe(t, name, name)
	}
}

func launchDaemon(t *testing.T, cli lifecycleCLI, name string) (*exec.Cmd, string) {
	t.Helper()

	state := filepath.Join(cli.root, "state", "sbxr")
	dir := filepath.Dir(host.DockerPath(state, name))

	// Kill only the child this test started. Never signal a PID from disk.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	cmd := exec.CommandContext(ctx, cli.binary, "_owner", "--daemon")

	cmd.Env = cli.env
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})

	waitForDaemon(t, dir)

	return cmd, dir
}

func waitForDaemon(t *testing.T, dir string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()

	for {
		if version, err := daemon.Inspect(ctx, dir); err == nil && version != "" {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatal("daemon did not become reachable")
		case <-tick.C:
		}
	}
}
