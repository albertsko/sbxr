package imagecache

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneCompletedOldBuilds(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	root := filepath.Join(home, "sbxr", "deps", "image")
	now := time.Unix(100000, 0)

	entries := make([]string, 8)
	for i := range entries {
		entries[i] = filepath.Join(root, fmt.Sprintf("%032x", i))

		build := filepath.Join(entries[i], "linux-amd64")
		if err := os.MkdirAll(build, 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(build, "SHA256SUMS"), nil, 0o644); err != nil {
			t.Fatal(err)
		}

		stamp := time.Unix(int64(i), 0)
		if err := os.Chtimes(entries[i], stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}

	outside := t.TempDir()

	link := filepath.Join(root, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	if err := Prune(home, outside, now); err != nil {
		t.Fatal(err)
	}

	for _, entry := range entries {
		if _, err := os.Stat(entry); err != nil {
			t.Fatal("pruned with outside keep path", err)
		}
	}

	if err := Prune(home, entries[0], now); err != nil {
		t.Fatal(err)
	}

	for i, entry := range entries {
		_, err := os.Stat(entry)
		if got, want := err == nil, i == 0 || i >= 4; got != want {
			t.Errorf("entry %d exists = %v, want %v", i, got, want)
		}
	}

	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink removed", err)
	}
}

func TestPruneKeepsRecentAndIncomplete(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	root := filepath.Join(home, "sbxr", "deps", "image")
	now := time.Unix(100000, 0)

	for i := range 8 {
		build := filepath.Join(root, fmt.Sprintf("%032x", i), "linux-arm64")
		if err := os.MkdirAll(build, 0o755); err != nil {
			t.Fatal(err)
		}

		if i != 0 {
			if err := os.WriteFile(filepath.Join(build, "SHA256SUMS"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}

		stamp := now.Add(-2 * time.Hour)
		if err := os.Chtimes(filepath.Dir(build), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}

	if err := Prune(home, filepath.Join(root, "keep"), now); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 8 {
		t.Fatalf("recent or incomplete builds removed: %d, %v", len(entries), err)
	}
}

func TestPruneDoesNotFollowDirectories(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	root := filepath.Join(home, "sbxr", "deps", "image")

	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(root), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outside, root); err != nil {
		t.Fatal(err)
	}

	for i := range 8 {
		build := filepath.Join(outside, fmt.Sprintf("%032x", i), "linux-amd64")
		if err := os.MkdirAll(build, 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(build, "SHA256SUMS"), nil, 0o644); err != nil {
			t.Fatal(err)
		}

		stamp := time.Unix(int64(i), 0)
		if err := os.Chtimes(filepath.Dir(build), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}

	if err := Prune(home, filepath.Join(root, "keep"), time.Now()); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 8 {
		t.Fatal("followed symlinked root", err)
	}

	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}

	for i := range 8 {
		entry := filepath.Join(root, fmt.Sprintf("%032x", i))
		if err := os.Mkdir(entry, 0o755); err != nil {
			t.Fatal(err)
		}

		target := filepath.Join(outside, fmt.Sprintf("%032x", i), "linux-amd64")
		if err := os.Symlink(target, filepath.Join(entry, "linux-amd64")); err != nil {
			t.Fatal(err)
		}

		stamp := time.Unix(int64(i), 0)
		if err := os.Chtimes(entry, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}

	if err := Prune(home, filepath.Join(root, "keep"), time.Now()); err != nil {
		t.Fatal(err)
	}

	entries, err = os.ReadDir(root)
	if err != nil || len(entries) != 8 {
		t.Fatal("followed symlinked architecture directory", err)
	}
}
