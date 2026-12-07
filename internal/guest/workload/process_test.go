package workload

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	exit42Command = "exit 42"
	sleepCommand  = "exec sleep 30"
	termSignal    = "SIGTERM"
)

func TestChildOwnerPreservesExit(t *testing.T) {
	t.Parallel()
	// Only wait on registered children in this test, leaving the test runner alone.
	children := NewChildren(t.Context(), false)

	_, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", exit42Command},
		[]*os.File{os.Stdin, os.Stdout, os.Stderr},
	)
	if err != nil {
		t.Fatalf("start real child: %v", err)
	}

	result := <-done
	if result.Code != 42 || result.Signal != "" {
		t.Fatalf("exit = %#v", result)
	}
}

func TestChildOwnerRecordsSignalAndExit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, command, signal string
		code                  int
	}{
		{name: "immediate_exit", command: exit42Command, code: 42},
		{name: "signal", command: "kill -TERM $$", signal: termSignal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			children := NewChildren(t.Context(), false)

			_, done, err := children.Start(
				"/bin/sh",
				[]string{"sh", "-c", tc.command},
				[]*os.File{os.Stdin, os.Stdout, os.Stderr},
			)
			if err != nil {
				t.Fatal(err)
			}

			supervisor := New(t.TempDir(), children)
			supervisor.recordExit(done)

			got := supervisor.Status()
			if got.Workload != "exited" || got.Signal != tc.signal {
				t.Fatalf("status = %#v", got)
			}

			if tc.signal != "" {
				if got.ExitCode != nil {
					t.Fatal("signal reported as exit code")
				}

				return
			}

			if got.ExitCode == nil || *got.ExitCode != tc.code {
				t.Fatalf("exit code = %v", got.ExitCode)
			}

			*got.ExitCode = 99
			if *supervisor.Status().ExitCode != 42 {
				t.Fatal("caller mutated stored exit code")
			}
		})
	}
}

func TestChildOwnerSignalsOnlyRegisteredChildren(t *testing.T) {
	t.Parallel()

	children := NewChildren(t.Context(), false)
	if err := children.Kill(os.Getpid(), unix.SIGTERM); err != nil {
		t.Fatal(err)
	}

	pid, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", sleepCommand},
		[]*os.File{os.Stdin, os.Stdout, os.Stderr},
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := children.Kill(pid, unix.SIGTERM); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-done:
		if got.Signal != termSignal {
			t.Fatalf("signal = %#v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("registered child did not receive signal")
	}
}

func TestFailedCleanupKeepsChildForStop(t *testing.T) {
	t.Parallel()

	children := NewChildren(t.Context(), false)

	pid, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", sleepCommand},
		[]*os.File{os.Stdin, os.Stdout, os.Stderr},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = children.Kill(pid, unix.SIGKILL)

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if errors.Is(unix.Kill(pid, 0), unix.ESRCH) {
				return
			}

			time.Sleep(time.Millisecond)
		}
	}()

	supervisor := New(t.TempDir(), children)
	supervisor.initialized = true
	supervisor.stopSignal = termSignal
	supervisor.track(done)

	cleanupErr := os.Remove(filepath.Join(t.TempDir(), "missing-container-state"))

	got := supervisor.failed(supervisor.cleanupFailure(t.Context(), errors.New("launch diagnostic"), cleanupErr))
	if !strings.Contains(got.Reason, "launch diagnostic") || !strings.Contains(got.Reason, "missing-container-state") {
		t.Errorf("lost diagnostics: %q", got.Reason)
	}

	select {
	case <-supervisor.exited:
		t.Error("live child reported reaped after failed cleanup")
	default:
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	err = supervisor.stopWithSignal(
		ctx,
		func(_ context.Context, signal string) error { return children.Kill(pid, unix.SignalNum(signal)) },
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
		t.Errorf("stop left child alive: %v", err)
	}

	if supervisor.Status().Workload != "failed" {
		t.Error("exit erased launch failure")
	}
}

func TestInvalidStopSignalFallsBackToTERM(t *testing.T) {
	t.Parallel()

	for _, signal := range []string{"-invalid", "SIGMISSING"} {
		t.Run(signal, func(t *testing.T) {
			t.Parallel()
			children := NewChildren(t.Context(), false)

			pid, done, err := children.Start(
				"/bin/sh",
				[]string{"sh", "-c", sleepCommand},
				[]*os.File{os.Stdin, os.Stdout, os.Stderr},
			)
			if err != nil {
				t.Fatal(err)
			}
			defer children.Kill(pid, unix.SIGKILL)

			supervisor := New(t.TempDir(), children)
			supervisor.stopSignal = signal
			supervisor.track(done)

			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()

			err = supervisor.stopWithSignal(ctx, func(_ context.Context, name string) error {
				number := unix.SignalNum(name)
				if number == 0 {
					number = -1
				}

				return children.Kill(pid, number)
			})
			if err != nil {
				t.Fatal(err)
			}

			if got := supervisor.Status().Signal; got != termSignal {
				t.Fatalf("stop delivered %s, want SIGTERM fallback", got)
			}
		})
	}
}

func TestChildExitWakesReaperWithoutSafetyTick(t *testing.T) {
	t.Parallel()
	children := newChildren(t.Context(), false, time.Hour)

	pid, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", exit42Command},
		[]*os.File{os.Stdin, os.Stdout, os.Stderr},
	)
	if err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-done:
		if got.Code != 42 {
			t.Fatalf("exit = %#v", got)
		}
	case <-time.After(time.Second):
		children.mu.Lock()
		children.wait(pid)
		children.mu.Unlock()
		t.Fatal("child exit did not wake reaper before safety tick")
	}
}

func TestCleanupTimeoutKeepsExitUnconfirmed(t *testing.T) {
	t.Parallel()
	children := NewChildren(t.Context(), false)

	pid, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", sleepCommand},
		[]*os.File{os.Stdin, os.Stdout, os.Stderr},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer children.Kill(pid, unix.SIGKILL)

	supervisor := New(t.TempDir(), children)
	supervisor.track(done)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got := supervisor.failed(supervisor.cleanupFailure(ctx, errors.New("launch diagnostic"), nil))
	if !strings.Contains(got.Reason, "launch diagnostic") ||
		!strings.Contains(got.Reason, "wait for failed container cleanup") {
		t.Errorf("cleanup timeout diagnostic: %q", got.Reason)
	}

	select {
	case <-supervisor.exited:
		t.Error("cleanup timeout reported child reaped")
	default:
	}

	if err := children.Kill(pid, unix.SIGTERM); err != nil {
		t.Fatal(err)
	}

	select {
	case <-supervisor.exited:
	case <-time.After(time.Second):
		t.Fatal("exit remained unobserved")
	}

	if supervisor.Status().Workload != "failed" {
		t.Fatal("exit erased launch failure")
	}
}

func TestChildOwnerReturnsShellSignalCode(t *testing.T) {
	t.Parallel()
	children := NewChildren(t.Context(), false)

	_, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", "kill -TERM $$"},
		[]*os.File{os.Stdin, os.Stdout, os.Stderr},
	)
	if err != nil {
		t.Fatal(err)
	}

	if result := <-done; result.Code != 143 || result.Signal != termSignal {
		t.Fatalf("shell signal status: %+v", result)
	}
}

func TestOldRegistrationCannotSignalReplacement(t *testing.T) {
	t.Parallel()
	children := NewChildren(t.Context(), false)

	pid, registration, err := children.Start(
		"/bin/sleep",
		[]string{"/bin/sleep", "30"},
		[]*os.File{os.Stdin, os.Stdout, os.Stderr},
	)
	if err != nil {
		t.Fatal(err)
	}

	oldSignal := func() error { return children.KillRegistered(pid, registration, unix.SIGTERM) }
	replacement := make(chan ChildExit, 1)

	children.mu.Lock()
	children.waiting[pid] = replacement

	children.mu.Unlock()
	defer func() { _ = children.KillRegistered(pid, replacement, unix.SIGKILL); <-replacement }()

	if err := oldSignal(); err != nil {
		t.Fatal(err)
	}

	select {
	case result := <-replacement:
		t.Fatalf("old registration signaled replacement: %+v", result)
	case <-time.After(100 * time.Millisecond):
	}
}
