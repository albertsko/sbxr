//go:build linux

package state

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestReadLinuxProcessStatMissingMetadata(t *testing.T) {
	t.Parallel()

	procDir := t.TempDir() // Inject a missing stat file without hiding the live PID from kill.
	if _, err := readLinuxProcessStat(procDir, os.Getpid()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("live PID with missing metadata: got %v, want metadata error", err)
	}

	child := exec.CommandContext(t.Context(), "true")
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}

	if _, err := readLinuxProcessStat(procDir, child.Process.Pid); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("reaped PID with missing metadata: got %v, want ESRCH", err)
	}
}

func TestParseLinuxStartTime(t *testing.T) {
	t.Parallel()

	const stat = "123 (name with ) parenthesis) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 4242 20 21"

	got, err := parseLinuxStartTime(stat)
	if err != nil {
		t.Fatal(err)
	}

	if got != 4242 {
		t.Fatalf("parseLinuxStartTime() = %d, want 4242", got)
	}
}
