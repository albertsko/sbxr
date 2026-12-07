package secrets

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

const (
	unsafeSymlink   = "symlink"
	unsafeFifo      = "fifo"
	unsafeDirectory = "directory"
	unsafeMode      = "mode"
	unsafeHardlink  = "hardlink"
)

func TestPrivateFileDescriptors(t *testing.T) {
	t.Parallel()

	directory, err := openDirectory(filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()

	if err := writePrivate(directory, "token", []byte("first")); err != nil {
		t.Fatal(err)
	}

	if err := writePrivate(directory, "token", []byte("second")); err != nil {
		t.Fatal(err)
	}

	got, err := readPrivate(directory, "token", 16384)
	if err != nil || string(got) != "second" {
		t.Fatalf("replacement failed: %v", err)
	}

	if _, err := readPrivate(directory, "token", 5); err == nil {
		t.Fatal("unbounded read")
	}

	entries, err := os.ReadDir(directory.Name())
	if err != nil || len(entries) != 1 {
		t.Fatal("temporary file leaked")
	}
	// The directory descriptor must survive a pathname replacement.
	original := directory.Name()
	if err := os.Rename(original, original+"-moved"); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(original, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := writePrivate(directory, "token", []byte("pinned")); err != nil {
		t.Fatal(err)
	}

	got, err = os.ReadFile(filepath.Join(original+"-moved", "token"))
	if err != nil || string(got) != "pinned" {
		t.Fatal("write escaped pinned directory")
	}

	if _, err := os.Stat(filepath.Join(original, "token")); !os.IsNotExist(err) {
		t.Fatal("wrote replacement directory")
	}
}

func TestPrivateFileRejectsUnsafeTargets(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{unsafeSymlink, unsafeFifo, unsafeDirectory, unsafeMode, unsafeHardlink} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			directory, err := openDirectory(filepath.Join(t.TempDir(), "private"))
			if err != nil {
				t.Fatal(err)
			}
			defer directory.Close()

			target := filepath.Join(directory.Name(), "token")

			switch kind {
			case unsafeSymlink:
				err = os.Symlink("outside", target)
			case unsafeFifo:
				err = unix.Mkfifo(target, 0o600)
			case unsafeDirectory:
				err = os.Mkdir(target, 0o700)
			case unsafeMode:
				err = os.WriteFile(target, []byte("private"), 0o644)
			case unsafeHardlink:
				err = os.WriteFile(target, []byte("private"), 0o600)
				if err == nil {
					err = os.Link(target, target+"-link")
				}
			}

			if err != nil {
				t.Fatal(err)
			}

			if _, err := readPrivate(directory, "token", 16384); err == nil {
				t.Fatal("unsafe read")
			}

			if err := writePrivate(
				directory,
				"token",
				[]byte("distinctive-secret-marker"),
			); err == nil ||
				strings.Contains(err.Error(), "distinctive-secret-marker") {
				t.Fatal("unsafe or unsanitized write")
			}
		})
	}
}

//nolint:paralleltest // Umask is process-wide; this test must finish before parallel tests start.
func TestPrivateTemporaryCleanup(t *testing.T) {
	directory, err := openDirectory(filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()

	previous := unix.Umask(0o777)
	err = writePrivate(directory, "token", []byte("value"))

	unix.Umask(previous)

	if err == nil {
		t.Fatal("accepted temporary file with wrong permissions")
	}

	entries, err := os.ReadDir(directory.Name())
	if err != nil || len(entries) != 0 {
		t.Fatal("failed write left a temporary file")
	}
}

func TestPrivateSnapshotSurvivesReplacement(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"token", "secrets.json"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			directory, err := openDirectory(filepath.Join(t.TempDir(), "private"))
			if err != nil {
				t.Fatal(err)
			}
			defer directory.Close()

			if err := writePrivate(directory, name, []byte("old-complete-value")); err != nil {
				t.Fatal(err)
			}

			fd, err := unix.Openat(
				int(directory.Fd()),
				name,
				unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC,
				0,
			)
			if err != nil {
				t.Fatal(err)
			}

			snapshot := os.NewFile(uintptr(fd), "snapshot")
			defer snapshot.Close()

			if err := writePrivate(directory, name, []byte("new-complete-value")); err != nil {
				t.Fatal(err)
			}

			if err := checkFile(snapshot, false); err != nil {
				t.Fatalf("valid replaced snapshot rejected: %v", err)
			}

			got, err := io.ReadAll(snapshot)
			if err != nil || string(got) != "old-complete-value" {
				t.Fatalf("old snapshot incomplete: %v", err)
			}

			got, err = readPrivate(directory, name, 16384)
			if err != nil || string(got) != "new-complete-value" {
				t.Fatalf("new snapshot incomplete: %v", err)
			}
		})
	}
}

func TestPrivateConcurrentReplacement(t *testing.T) {
	t.Parallel()

	directory, err := openDirectory(filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()

	oldValue := bytes.Repeat([]byte("a"), 16384)
	newValue := bytes.Repeat([]byte("b"), 16384)

	if err := writePrivate(directory, "token", oldValue); err != nil {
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

					if err := writePrivate(directory, "token", value); err != nil {
						t.Error(err)
						return
					}

					continue
				}

				got, err := readPrivate(directory, "token", MaxValueBytes)
				if err != nil || (!bytes.Equal(got, oldValue) && !bytes.Equal(got, newValue)) {
					t.Errorf("partial concurrent read: %v", err)
					return
				}
			}
		})
	}

	group.Wait()

	entries, err := os.ReadDir(directory.Name())
	if err != nil || len(entries) != 1 {
		t.Fatal("replacement left temporary files")
	}
}
