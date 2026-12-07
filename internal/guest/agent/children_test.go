package agent

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestHelperOutputDrainsAndReportsTruncation(t *testing.T) {
	t.Parallel()

	server := New(DefaultConfig())

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	data, err := server.commandOutput(ctx, "/bin/sh", "-c", "exec head -c 2097152 /dev/zero")
	if len(data) != 1<<20 || err == nil || !strings.Contains(err.Error(), "truncated") || ctx.Err() != nil {
		t.Fatalf("helper output len=%d error=%v context=%v", len(data), err, ctx.Err())
	}
}

func TestHelperCaptureReportsReadError(t *testing.T) {
	t.Parallel()

	file, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}

	file.Close()

	if _, err := captureHelper(file); err == nil {
		t.Fatal("discarded helper read error")
	}
}

func TestHelperStdoutExcludesWarnings(t *testing.T) {
	t.Parallel()

	server := New(DefaultConfig())

	data, err := server.commandOutput(t.Context(), "/bin/sh", "-c", "printf running; printf warning >&2")
	if err != nil || string(data) != "running" {
		t.Fatalf("parsed helper stdout: %q %v", data, err)
	}
}
