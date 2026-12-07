package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

//nolint:paralleltest // Concurrent forks temporarily inherit open lock descriptors until exec.
func TestFlockCommand(t *testing.T) {
	const (
		fdFlag      = "--fd"
		timeoutFlag = "--timeout"
	)

	executable := filepath.Join(t.TempDir(), "sbxr-build")

	build := exec.CommandContext(t.Context(), "go", "build", "-o", executable, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}

	t.Run("flags", func(t *testing.T) {
		t.Parallel()

		for _, test := range []struct {
			name string
			args []string
			code int
		}{
			{"missing fd", nil, 2},
			{"negative fd", []string{fdFlag, "-1"}, 2},
			{"invalid fd", []string{fdFlag, "x"}, 2},
			{"negative timeout", []string{fdFlag, "3", timeoutFlag, "-1"}, 2},
			{"invalid timeout", []string{fdFlag, "3", timeoutFlag, "x"}, 2},
			{"overflow timeout", []string{fdFlag, "3", timeoutFlag, "999999999999999999999"}, 2},
			{"extra argument", []string{fdFlag, "3", "extra"}, 2},
			{"unknown flag", []string{"--nope"}, 2},
			{"closed fd", []string{fdFlag, "2147483647", timeoutFlag, "0"}, 1},
		} {
			t.Run(test.name, func(t *testing.T) {
				t.Parallel()

				args := append([]string{"flock"}, test.args...)
				command := exec.CommandContext(t.Context(), executable, args...)

				output, err := command.CombinedOutput()
				if command.ProcessState == nil || command.ProcessState.ExitCode() != test.code {
					t.Fatalf("exit = %v, want %d: %s", err, test.code, output)
				}
			})
		}
	})

	t.Run("inherited descriptor retains lock", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "lock")
		holder := openFlockTestFile(t, path)
		contender := openFlockTestFile(t, path)

		command := exec.CommandContext(t.Context(), executable, "flock", fdFlag, "3", timeoutFlag, "0")

		command.ExtraFiles = []*os.File{holder}
		if output, err := command.CombinedOutput(); err != nil || len(output) != 0 {
			t.Fatalf("flock: %v: %s", err, output)
		}

		err := syscall.Flock(int(contender.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatalf("lock after helper exit = %v, want EWOULDBLOCK", err)
		}

		if err := holder.Close(); err != nil {
			t.Fatal(err)
		}

		if err := syscall.Flock(int(contender.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatalf("lock after holder closes: %v", err)
		}
	})

	t.Run("rejects acquisition after deadline", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "lock")
		holder := openFlockTestFile(t, path)
		contender := openFlockTestFile(t, path)

		if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}

		started := time.Now()
		deadline := started.Add(time.Second)
		paused := false
		now := func() time.Time {
			if paused {
				return deadline.Add(time.Nanosecond)
			}

			// Return the pre-pause snapshot, then resume after the deadline with the holder released.
			paused = true

			if err := holder.Close(); err != nil {
				t.Fatal(err)
			}

			return started
		}

		if err := flockUntil(int(contender.Fd()), deadline, now); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("acquisition after deadline = %v, want DeadlineExceeded", err)
		}
	})

	t.Run("one total deadline", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "lock")

		holder := openFlockTestFile(t, path)
		if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}

		contender := openFlockTestFile(t, path)

		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()

		command := exec.CommandContext(ctx, executable, "flock", fdFlag, "3", timeoutFlag, "0.15")
		command.ExtraFiles = []*os.File{contender}
		began := time.Now()
		output, err := command.CombinedOutput()
		elapsed := time.Since(began)

		if command.ProcessState == nil || command.ProcessState.ExitCode() != 1 ||
			!strings.Contains(string(output), "context deadline exceeded") {
			t.Fatalf("timeout = %v: %s", err, output)
		}

		if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
			t.Fatalf("timeout elapsed = %s, want 150ms within scheduling tolerance", elapsed)
		}
	})
}

func openFlockTestFile(t *testing.T, path string) *os.File {
	t.Helper()

	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = file.Close() })

	return file
}
