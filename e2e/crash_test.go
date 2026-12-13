package e2e

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	host "github.com/albertsko/sbxr/internal/host/runtime"
)

func TestOwnerCrashRecovery(t *testing.T) {
	t.Parallel()

	const name = "crash"

	cli := lifecycle(t, name)

	// The probe does not fsync. Commit the marker before the boot we kill.
	cli.run(t, 0, startCommand, name)
	cli.probe(t, name, "committed", "committed")
	cli.run(t, 0, "stop", name)

	owner := startCrashOwner(t, cli, name)
	cli.probe(t, name, "committed")

	state := filepath.Join(cli.root, "state", "sbxr")

	disk, err := os.OpenFile(filepath.Join(state, "vms", name, "disk.raw"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()

	// Losing the control socket must not let another writer take over.
	if err := os.Remove(strings.TrimSuffix(host.DockerPath(state, name), ".docker")); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{startCommand, name}, {"rm", name}} {
		if diag := cli.run(t, 1, args...); !strings.Contains(diag, "running") {
			t.Fatalf("sbxr %q: expected ownership conflict, got %q", args, diag)
		}
	}

	const exclusive = unix.LOCK_EX | unix.LOCK_NB
	if err := unix.Flock(int(disk.Fd()), exclusive); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("expected live owner to hold the disk lock, got %v", err)
	}

	if err := owner.Process.Kill(); err != nil {
		t.Fatal(err)
	}

	_ = owner.Wait()

	// Stand in for a competing writer while the directory lock is free.
	if err := unix.Flock(int(disk.Fd()), exclusive); err != nil {
		t.Fatalf("disk still locked after owner death: %v", err)
	}

	if diag := cli.run(t, 1, startCommand, name); !strings.Contains(diag, "lock VM disk") {
		t.Fatalf("expected disk lock conflict, got %q", diag)
	}

	if err := unix.Flock(int(disk.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}

	cli.run(t, 0, startCommand, name)
	cli.probe(t, name, "committed")
	cli.probe(t, name, "recovered", "recovered")
	cli.run(t, 0, "stop", name)
	cli.run(t, 0, startCommand, name)
	cli.probe(t, name, "recovered")
	cli.run(t, 0, "stop", name)
}

func startCrashOwner(t *testing.T, cli lifecycleCLI, name string) *exec.Cmd {
	t.Helper()

	// Keep a child handle so the test never signals a PID read from disk.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)

	cmd := exec.CommandContext(ctx, cli.binary, "_owner", name)
	cmd.Env, cmd.Stdin, cmd.Stderr = cli.env, strings.NewReader("{}"), os.Stderr

	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})

	const ready = "ready\n"

	if line, err := bufio.NewReader(pipe).ReadString('\n'); err != nil || line != ready {
		logBootFailure(t, cli.root, name)
		t.Fatalf("owner readiness: %q, %v", line, err)
	}

	return cmd
}
