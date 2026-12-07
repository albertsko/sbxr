package fixture

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/daemon"
)

// StartDaemon launches the private daemon and joins it during cleanup.
// The returned process lets crash tests kill the daemon without stopping VMs.
func StartDaemon(t *testing.T, vm VM) *os.Process {
	t.Helper()

	log, err := os.CreateTemp(t.TempDir(), "daemon-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = log.Close() })
	// #nosec G204 -- VM.Binary is the normal build artifact in a private test profile.
	command := exec.CommandContext(context.Background(), vm.Binary, "__daemon")
	command.Env = vm.Env

	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	var waitErr error
	go func() { waitErr = command.Wait(); close(done) }()

	t.Cleanup(func() {
		_ = command.Process.Signal(syscall.SIGTERM)

		select {
		case <-done:
		case <-time.After(40 * time.Second):
			_ = command.Process.Kill()

			<-done
			t.Error("private daemon did not stop within 40 seconds")
		}
	})

	values := make(map[string]string)

	for _, item := range vm.Env {
		key, value, _ := strings.Cut(item, "=")
		values[key] = value
	}

	run := filepath.Join(values["XDG_RUNTIME_DIR"], "sbxr")
	if runtime.GOOS != linuxOS {
		run = filepath.Join(values["HOME"], ".sbxr", "run")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		if _, _, err := (daemon.Client{Run: run}).List(ctx); err == nil {
			return command.Process
		}

		select {
		case <-done:
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("private daemon exited: %v\n%s", waitErr, data)
		case <-ctx.Done():
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("private daemon unavailable: %v\n%s", ctx.Err(), data)
		case <-ticker.C:
		}
	}
}
