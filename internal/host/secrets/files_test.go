package secrets

import (
	"os"
	"path/filepath"
	"strings"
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
