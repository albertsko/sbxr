package e2e

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestCommandStream(t *testing.T) {
	t.Parallel()

	const name = "streams"

	cli := lifecycle(t, name)
	cli.run(t, 0, "start", name)

	command := func(t *testing.T, mode string) *exec.Cmd {
		t.Helper()

		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		t.Cleanup(cancel)

		cmd := exec.CommandContext(ctx, cli.binary, execCommand, name, "--", probePath, "stream", mode)
		cmd.Env = cli.env

		return cmd
	}

	t.Run("pipe", func(t *testing.T) {
		t.Parallel()

		payload := bytes.Repeat([]byte{0, 1, 2, 255, 10}, 1<<20)

		var diag bytes.Buffer

		cmd := command(t, "pipe")
		cmd.Stdin = bytes.NewReader(payload)
		cmd.Stderr = &diag

		out, err := cmd.Output()
		if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 42 || !bytes.Equal(out, payload) || diag.String() != "diagnostic\n" {
			t.Fatalf("stream: %v, %d output bytes, stderr %q", err, len(out), diag.String())
		}
	})

	t.Run("terminal", func(t *testing.T) {
		t.Parallel()

		cmd := command(t, "tty")

		terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 33, Cols: 91})
		if err != nil {
			t.Fatal(err)
		}
		defer terminal.Close()

		out, readErr := io.ReadAll(terminal)
		if err := cmd.Wait(); err != nil || readErr != nil && !errors.Is(readErr, syscall.EIO) || strings.TrimSpace(string(out)) != "91x33" {
			t.Fatalf("terminal: %v, read %v: %q", err, readErr, out)
		}
	})

	t.Run("signal", func(t *testing.T) {
		t.Parallel()

		cmd := command(t, "signal")

		pipe, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}

		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}

		scanner := bufio.NewScanner(pipe)
		if !scanner.Scan() || scanner.Text() != "ready" {
			t.Fatal("guest did not report readiness")
		}

		if err := cmd.Process.Signal(syscall.SIGUSR1); err != nil {
			t.Fatal(err)
		}

		if !scanner.Scan() || scanner.Text() != "received" {
			t.Fatal("guest did not receive SIGUSR1")
		}

		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	})
}
