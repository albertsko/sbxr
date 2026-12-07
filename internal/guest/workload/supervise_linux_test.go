package workload

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestAdoptedOrphanIsReaped(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_REAPER_TEST_CHILD") != "1" {
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAdoptedOrphanIsReaped$")

		command.Env = append(os.Environ(), "SBXR_REAPER_TEST_CHILD=1")

		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated reaper: %v\n%s", err, output)
		}

		return
	}
	// Isolate wait4(-1) from the parent test runner and its other subprocesses.
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}

	children := NewChildren(t.Context(), true)

	output, err := os.Create(filepath.Join(t.TempDir(), "pid"))
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()

	_, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", "(sleep 0.1; exit 0) & echo $!"},
		[]*os.File{os.Stdin, output, os.Stderr},
	)
	if err != nil {
		t.Fatal(err)
	}

	if result := <-done; result.Code != 0 {
		t.Fatalf("parent exit: %#v", result)
	}

	data, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(unix.Kill(pid, 0), unix.ESRCH) {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("orphan %d remained alive or zombie", pid)
}
