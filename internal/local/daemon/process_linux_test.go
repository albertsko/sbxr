//go:build linux

package daemon

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/state"
	"golang.org/x/sys/unix"
)

func TestSignalVerifiedExitedProcess(t *testing.T) {
	t.Parallel()

	child := exec.CommandContext(t.Context(), "cat")

	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = input.Close(); _ = child.Process.Kill(); _ = child.Wait() })

	if _, err := input.Write([]byte("ready\n")); err != nil {
		t.Fatal(err)
	}

	if _, err := bufio.NewReader(output).ReadString('\n'); err != nil {
		t.Fatal(err)
	}

	identity, err := state.CaptureProcess(child.Process.Pid, state.ProcessVM, 1)
	if err != nil {
		t.Fatal(err)
	}

	if err := input.Close(); err != nil {
		t.Fatal(err)
	}

	// Leave the exited child unreaped so kill(pid, 0) still reports a process.
	var info unix.Siginfo
	if err := unix.Waitid(unix.P_PID, child.Process.Pid, &info, unix.WEXITED|unix.WNOWAIT, nil); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Kill(child.Process.Pid, 0); err != nil {
		t.Fatalf("unreaped child: %v", err)
	}

	if confirmedExit(identity) {
		t.Error("unreaped child was confirmed exited")
	}

	if err := signalVerified(identity, syscall.SIGTERM); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("signal unreaped child: got %v, want executable not found", err)
	}

	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}

	if !confirmedExit(identity) {
		t.Fatal("reaped child was not confirmed exited")
	}

	if err := signalVerified(identity, syscall.SIGTERM); err != nil {
		t.Fatalf("signal reaped child: %v", err)
	}
}

func TestSignalVerifiedZombieLeaderLiveSibling(t *testing.T) {
	t.Parallel()

	executable := filepath.Join(t.TempDir(), "zombie-leader")

	build := exec.CommandContext(t.Context(), "cc", "-pthread", "-o", executable, "testdata/zombie-leader.c")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build threaded process fixture: %v\n%s", err, output)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	child := exec.CommandContext(ctx, executable)

	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = input.Close(); _ = child.Process.Kill(); _ = child.Wait() })

	reader := bufio.NewReader(output)
	if line, err := reader.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("wait for live leader: %q, %v", line, err)
	}

	identity, err := state.CaptureProcess(child.Process.Pid, state.ProcessVM, 1)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := input.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}

	if line, err := reader.ReadString('\n'); err != nil || line != "leader exited\n" {
		t.Fatalf("wait for zombie leader: %q, %v", line, err)
	}

	if confirmedExit(identity) {
		t.Fatal("zombie leader with live sibling was confirmed exited")
	}

	if err := signalVerified(identity, syscall.SIGTERM); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("signal unverifiable threaded process: got %v, want executable not found", err)
	}

	if _, err := input.Write([]byte("still alive\n")); err != nil {
		t.Fatal(err)
	}

	if line, err := reader.ReadString('\n'); err != nil || line != "still alive\n" {
		t.Fatalf("live sibling was signaled: %q, %v", line, err)
	}

	if err := input.Close(); err != nil {
		t.Fatal(err)
	}

	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}

	if !confirmedExit(identity) {
		t.Fatal("reaped threaded process was not confirmed exited")
	}
}

func TestSignalVerifiedLiveDeletedExecutable(t *testing.T) {
	t.Parallel()

	source, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	executable := filepath.Join(t.TempDir(), "cat")
	if err := os.WriteFile(executable, data, 0o700); err != nil {
		t.Fatal(err)
	}

	child := exec.CommandContext(t.Context(), executable)

	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = input.Close(); _ = child.Process.Kill(); _ = child.Wait() })

	if _, err := input.Write([]byte("ready\n")); err != nil {
		t.Fatal(err)
	}

	if _, err := bufio.NewReader(output).ReadString('\n'); err != nil {
		t.Fatal(err)
	}

	identity, err := state.CaptureProcess(child.Process.Pid, state.ProcessVM, 1)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(executable); err != nil {
		t.Fatal(err)
	}

	if confirmedExit(identity) {
		t.Fatal("live process with deleted executable was confirmed exited")
	}

	if err := signalVerified(identity, syscall.SIGTERM); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unverifiable live process: got %v, want executable not found", err)
	}

	if _, err := input.Write([]byte("still alive\n")); err != nil {
		t.Fatal(err)
	}

	if _, err := bufio.NewReader(output).ReadString('\n'); err != nil {
		t.Fatalf("live process was signaled: %v", err)
	}
}
