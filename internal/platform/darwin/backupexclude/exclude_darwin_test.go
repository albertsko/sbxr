package backupexclude_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/platform/darwin/backupexclude"
)

func TestExcludeRealTimeMachine(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	//nolint:usetesting // System temporary directories can inherit a Time Machine exclusion.
	root, err := os.MkdirTemp(
		home,
		".sbxr-backup-test-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove backup exclusion test directory: %v", err)
		}
	})

	dir := filepath.Join(root, "private CA")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	requireTimeMachineStatus(t, dir, "[Included]")

	if err := backupexclude.Exclude(t.Context(), dir); err != nil {
		t.Fatal(err)
	}

	requireTimeMachineStatus(t, dir, "[Excluded]")

	// Reopening an already excluded store must preserve the exclusion.
	if err := backupexclude.Exclude(t.Context(), dir); err != nil {
		t.Fatal(err)
	}

	moved := filepath.Join(root, "moved CA")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}

	requireTimeMachineStatus(t, moved, "[Excluded]")
}

func TestExcludeRejectsInvalidDirectory(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(root, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"relative", file, link, filepath.Join(root, "missing")} {
		if err := backupexclude.Exclude(t.Context(), path); err == nil {
			t.Errorf("Exclude(%q) succeeded for an invalid directory", path)
		}
	}
}

func TestExcludeHonorsCanceledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := backupexclude.Exclude(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Exclude with canceled context = %v, want context.Canceled", err)
	}
}

func requireTimeMachineStatus(t *testing.T, dir, want string) {
	t.Helper()

	output, err := exec.CommandContext(
		t.Context(),
		"/usr/bin/tmutil",
		"isexcluded",
		dir,
	).Output()
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(strings.TrimSpace(string(output)), want) {
		t.Fatalf("tmutil isexcluded output = %q, want %s", output, want)
	}
}
