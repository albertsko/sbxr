package guestclient_test

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/agent"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestShellAndResize(t *testing.T) {
	t.Parallel()

	config := agent.DefaultConfig()
	config.Shell = "/bin/sh"
	config.UnscopedShell = true // This PTY test runs outside the systemd guest.
	client := startAgent(t, config)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	shell, err := client.OpenShell(ctx, guestapi.ShellResize{Rows: 24, Columns: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer shell.Close()

	if err := shell.Resize(ctx, guestapi.ShellResize{Rows: 40, Columns: 120}); err != nil {
		t.Fatal(err)
	}

	if _, err := io.WriteString(shell, "printf 'shell-ok\\n'\nexit\n"); err != nil {
		t.Fatal(err)
	}

	output, err := io.ReadAll(shell)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(output, []byte("shell-ok")) {
		t.Errorf("shell output %q does not contain shell-ok", output)
	}
}
