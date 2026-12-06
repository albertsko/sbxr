package state

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestAtomicWriteReplacesPrivateFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	old, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = old.Close() }()

	if err := AtomicWrite(path, []byte("new")); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(path)
	if err != nil || string(got) != "new" {
		t.Fatalf("new file = %q, %v", got, err)
	}

	got, err = io.ReadAll(old)
	if err != nil || string(got) != "old" {
		t.Fatalf("old open file = %q, %v", got, err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Fatalf("unexpected entries: %v", entries)
	}
}

func TestAtomicWriteFailureCleansTemporaryFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	target := filepath.Join(dir, "existing-directory")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := AtomicWrite(target, []byte("new")); err == nil {
		t.Fatal("replaced a directory with a file")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 1 || entries[0].Name() != "existing-directory" || !entries[0].IsDir() {
		t.Fatalf("failed replacement changed directory: %v", entries)
	}
}

func TestPrivateDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	path := filepath.Join(root, "private")
	if err := ensurePrivateDirectory(path); err != nil {
		t.Fatal(err)
	}

	if err := ensurePrivateDirectory(path); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o700 {
		t.Fatalf("mode = %o, want 700", info.Mode().Perm())
	}

	link := filepath.Join(root, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}

	if err := ensurePrivateDirectory(link); err == nil {
		t.Fatal("accepted symlink directory")
	}

	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := ensurePrivateDirectory(path); err == nil {
		t.Fatal("accepted public directory")
	}
}
