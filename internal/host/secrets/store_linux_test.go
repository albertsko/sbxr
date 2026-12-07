package secrets

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

func testStore(t *testing.T) *Store {
	t.Helper()

	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { store.Close() })

	return store
}

func TestSecretPrivateFiles(t *testing.T) {
	t.Parallel()

	store := testStore(t)
	if err := store.Set(t.Context(), "token", []byte("first")); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		path string
		mode os.FileMode
	}{
		{store.directory.Name(), 0o700},
		{filepath.Join(store.directory.Name(), "token"), 0o600},
	} {
		info, err := os.Stat(tt.path)
		if err != nil || info.Mode().Perm() != tt.mode {
			t.Fatalf("mode %s: %v", tt.path, err)
		}
	}

	if err := os.WriteFile(
		filepath.Join(store.directory.Name(), ".tmp-abandoned"),
		[]byte("private"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	names, err := store.Names(t.Context())
	if err != nil || !slices.Equal(names, []string{"token"}) {
		t.Fatalf("names: %v %v", names, err)
	}

	for _, value := range [][]byte{nil, []byte("bad\nvalue"), bytes.Repeat([]byte("x"), 16385)} {
		if err := os.WriteFile(filepath.Join(store.directory.Name(), "token"), value, 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := store.Read(t.Context(), "token"); err == nil {
			t.Fatal("accepted invalid persisted bytes")
		}
	}
}

func TestSecretUnsafeFiles(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{
		unsafeSymlink, unsafeFifo, unsafeDirectory, unsafeMode, "special-mode", unsafeHardlink, "owner",
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			store := testStore(t)
			path := filepath.Join(store.directory.Name(), "token")

			var err error

			switch kind {
			case unsafeSymlink:
				err = os.Symlink("outside", path)
			case unsafeFifo:
				err = unix.Mkfifo(path, 0o600)
			case unsafeDirectory:
				err = os.Mkdir(path, 0o700)
			default:
				err = os.WriteFile(path, []byte("first"), 0o600)
				if err != nil {
					t.Fatal(err)
				}

				switch kind {
				case unsafeMode:
					err = os.Chmod(path, 0o644)
				case "special-mode":
					err = os.Chmod(path, 0o600|os.ModeSetuid)
				case unsafeHardlink:
					err = os.Link(path, path+"-alias")
				case "owner":
					if os.Getuid() == 0 {
						err = os.Chown(path, 1, -1)
					} else {
						err = exec.CommandContext(t.Context(), "sudo", "-n", "chown", "0", "--", path).Run()
						if err != nil && os.Getenv("CI") != "true" {
							t.Skip("wrong-owner fixture requires passwordless sudo")
						}
					}
				}
			}

			if err != nil {
				t.Fatal(err)
			}

			if _, err := store.Read(t.Context(), "token"); err == nil {
				t.Fatal("read unsafe file")
			}

			if err := store.Set(t.Context(), "token", []byte("second")); err == nil {
				t.Fatal("replaced unsafe file")
			}

			if _, err := store.Names(t.Context()); err == nil {
				t.Fatal("listed unsafe file")
			}

			if err := store.Remove(t.Context(), "token"); err == nil {
				t.Fatal("removed unsafe file")
			}
		})
	}
}

func TestSecretUnsafeDirectories(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"state-mode", "state-symlink", "secrets-mode", "secrets-symlink", "secrets-file"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()

			state := filepath.Join(root, "state")
			if err := os.Mkdir(state, 0o700); err != nil {
				t.Fatal(err)
			}

			var err error

			switch kind {
			case "state-mode":
				err = os.Chmod(state, 0o755)
			case "state-symlink":
				err = os.Rename(state, state+"-real")
				if err == nil {
					err = os.Symlink(state+"-real", state)
				}
			case "secrets-mode":
				err = os.Mkdir(filepath.Join(state, "secrets"), 0o755)
			case "secrets-symlink":
				err = os.Symlink(root, filepath.Join(state, "secrets"))
			case "secrets-file":
				err = os.WriteFile(filepath.Join(state, "secrets"), []byte("file"), 0o600)
			}

			if err != nil {
				t.Fatal(err)
			}

			store, err := Open(t.Context(), state)
			if err == nil {
				store.Close()
				t.Fatal("opened unsafe directory")
			}
		})
	}
}

func TestSecretConcurrentReplacement(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	oldValue := bytes.Repeat([]byte("a"), 16384)
	newValue := bytes.Repeat([]byte("b"), 16384)

	if err := store.Set(t.Context(), "token", oldValue); err != nil {
		t.Fatal(err)
	}

	var group sync.WaitGroup
	for worker := range 4 {
		group.Go(func() {
			for iteration := range 100 {
				if worker == 0 {
					value := oldValue
					if iteration%2 == 0 {
						value = newValue
					}

					if err := store.Set(t.Context(), "token", value); err != nil {
						t.Error(err)
						return
					}

					continue
				}

				got, err := store.Read(t.Context(), "token")
				if err != nil || (!bytes.Equal(got, oldValue) && !bytes.Equal(got, newValue)) {
					t.Error(fmt.Errorf("partial concurrent read: %w", err))
					return
				}
			}
		})
	}

	group.Wait()

	entries, err := os.ReadDir(store.directory.Name())
	if err != nil || len(entries) != 1 {
		t.Fatal("replacement left temporary files")
	}
}
