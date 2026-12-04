package imagecache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func cacheFixture(t *testing.T) (string, string, time.Time) {
	t.Helper()

	home := t.TempDir()

	root := filepath.Join(home, "sbxr", "deps", "image")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	return home, root, time.Unix(100000, 0)
}

func cacheEntry(t *testing.T, root, name string, completed bool, stamp time.Time) string {
	t.Helper()

	entry := filepath.Join(root, name)

	build := filepath.Join(entry, "linux-amd64")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}

	if completed {
		if err := os.WriteFile(filepath.Join(build, "SHA256SUMS"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cacheTime(t, entry, stamp)

	return entry
}

func cacheTime(t *testing.T, name string, stamp time.Time) {
	t.Helper()

	if err := os.Chtimes(name, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func oldBuilds(t *testing.T, root string, count int) []string {
	t.Helper()

	entries := make([]string, count)
	for i := range entries {
		entries[i] = cacheEntry(t, root, fmt.Sprintf("%032x", i), true, time.Unix(int64(i), 0))
	}

	return entries
}

func TestPruneCompletedOldBuilds(t *testing.T) {
	t.Parallel()

	for _, noncanonical := range []bool{false, true} {
		t.Run(fmt.Sprint(noncanonical), func(t *testing.T) {
			t.Parallel()

			home, root, now := cacheFixture(t)
			entries := oldBuilds(t, root, 8)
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

			keep := entries[0]
			if noncanonical {
				keep = root + "/./" + filepath.Base(keep)
			}

			if err := Prune(home, keep, now); err != nil {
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
		})
	}
}

func TestPruneKeepsRecent(t *testing.T) {
	t.Parallel()

	home, root, now := cacheFixture(t)
	for i := range 8 {
		stamp := now.Add(-2 * time.Hour)
		if i == 0 {
			stamp = stamp.Add(time.Second)
		}

		cacheEntry(t, root, fmt.Sprintf("%032x", i), true, stamp)
	}

	if err := Prune(home, filepath.Join(root, "keep"), now); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 8 {
		t.Fatalf("recent builds removed: %d, %v", len(entries), err)
	}
}

func TestPruneExclusions(t *testing.T) {
	t.Parallel()

	const unrelated = "unrelated"
	for _, kind := range []string{
		"incomplete", "empty", unrelated, "architecture-file", "marker-directory", "marker-symlink",
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			home, root, now := cacheFixture(t)
			oldBuilds(t, root, 5)

			name := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			if kind == unrelated {
				name = unrelated
			}

			entry := cacheEntry(t, root, name, kind != "incomplete", time.Unix(-100, 0))
			if kind == "empty" {
				if err := os.RemoveAll(filepath.Join(entry, "linux-amd64")); err != nil {
					t.Fatal(err)
				}
			}

			build := filepath.Join(entry, "linux-amd64")
			marker := filepath.Join(build, "SHA256SUMS")

			switch kind {
			case "architecture-file":
				if err := os.RemoveAll(build); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(build, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			case "marker-directory":
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}

				if err := os.Mkdir(marker, 0o755); err != nil {
					t.Fatal(err)
				}
			case "marker-symlink":
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}

				target := filepath.Join(t.TempDir(), "regular-marker")
				if err := os.WriteFile(target, nil, 0o644); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(target, marker); err != nil {
					t.Fatal(err)
				}
			}

			cacheTime(t, entry, time.Unix(-100, 0))

			if err := Prune(home, filepath.Join(root, "keep"), now); err != nil {
				t.Fatal(err)
			}

			if _, err := os.Stat(entry); err != nil {
				t.Fatal("deleted excluded entry", err)
			}

			if _, err := os.Stat(filepath.Join(root, fmt.Sprintf("%032x", 0))); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("control old completed entry was not deleted", err)
			}
		})
	}
}

func TestPruneDoesNotFollowDirectories(t *testing.T) {
	t.Parallel()

	home, root, now := cacheFixture(t)
	outside := t.TempDir()
	oldBuilds(t, outside, 8)

	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outside, root); err != nil {
		t.Fatal(err)
	}

	if err := Prune(home, filepath.Join(root, "keep"), now); err != nil {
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
		name := fmt.Sprintf("%032x", i)
		entry := cacheEntry(t, root, name, false, time.Unix(int64(i), 0))

		build := filepath.Join(entry, "linux-amd64")
		if err := os.Remove(build); err != nil {
			t.Fatal(err)
		}

		if err := os.Symlink(filepath.Join(outside, name, "linux-amd64"), build); err != nil {
			t.Fatal(err)
		}

		cacheTime(t, entry, time.Unix(int64(i), 0))
	}

	if err := Prune(home, filepath.Join(root, "keep"), now); err != nil {
		t.Fatal(err)
	}

	entries, err = os.ReadDir(root)
	if err != nil || len(entries) != 8 {
		t.Fatal("followed symlinked architecture directory", err)
	}
}

func TestPruneReportsResolutionError(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	if err := os.Symlink("sbxr", filepath.Join(home, "sbxr")); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(home, "sbxr", "deps", "image")
	if err := Prune(home, filepath.Join(root, "keep"), time.Now()); err == nil {
		t.Fatal("silently ignored symlink resolution loop")
	}
}

func TestPruneReportsPermissionErrors(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}

	for _, location := range []string{"resolution", "root", "entry", "marker"} {
		t.Run(location, func(t *testing.T) {
			t.Parallel()

			home, root, now := cacheFixture(t)
			entry := cacheEntry(t, root, fmt.Sprintf("%032x", 0), true, time.Unix(0, 0))

			locked := map[string]string{
				"resolution": filepath.Join(home, "sbxr"), "root": root,
				"entry": entry, "marker": filepath.Join(entry, "linux-amd64"),
			}[location]
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() {
				if err := os.Chmod(locked, 0o755); err != nil {
					t.Error(err)
				}
			})

			if err := Prune(home, filepath.Join(root, "keep"), now); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("permission error was not propagated: %v", err)
			}
		})
	}
}
