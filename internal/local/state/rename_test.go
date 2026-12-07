package state_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/albertsko/sbxr/internal/local/state"
)

func TestRenameNoReplace(t *testing.T) {
	const (
		fileKind      = "file"
		directoryKind = "directory"
		missingParent = "missing parent"
	)

	t.Parallel()

	for _, directory := range []bool{false, true} {
		t.Run("race/"+map[bool]string{false: fileKind, true: directoryKind}[directory], func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			target := filepath.Join(root, "target")

			sources := []string{filepath.Join(root, "one"), filepath.Join(root, "two")}
			for i, source := range sources {
				path := source
				if directory {
					if err := os.Mkdir(source, 0o700); err != nil {
						t.Fatal(err)
					}

					path = filepath.Join(source, "data")
				}

				if err := os.WriteFile(path, []byte{byte('a' + i)}, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			start := make(chan struct{})
			results := make(chan int, 2)

			for i, source := range sources {
				go func() {
					<-start

					err := state.RenameNoReplace(source, target)
					if err == nil {
						results <- i
						return
					}

					if !errors.Is(err, os.ErrExist) {
						t.Errorf("rename: %v", err)
					}

					results <- -1
				}()
			}

			close(start)

			first, second := <-results, <-results
			if (first < 0) == (second < 0) {
				t.Fatalf("winners = %d, %d", first, second)
			}

			winner := max(first, second)

			if directory {
				target = filepath.Join(target, "data")
			}

			data, err := os.ReadFile(target)
			if err != nil || string(data) != string(rune('a'+winner)) {
				t.Fatalf("winner bytes = %q, %v", data, err)
			}
		})
	}

	for _, kind := range []string{fileKind, directoryKind, "symlink", missingParent} {
		t.Run("existing/"+kind, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()

			source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
			if err := os.WriteFile(source, []byte("new"), 0o600); err != nil {
				t.Fatal(err)
			}

			switch kind {
			case fileKind:
				if err := os.WriteFile(target, []byte("keep me"), 0o600); err != nil {
					t.Fatal(err)
				}
			case directoryKind:
				if err := os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink("absent", target); err != nil {
					t.Fatal(err)
				}
			case missingParent:
				target = filepath.Join(target, "absent")
			}

			before, _ := os.Lstat(target)

			err := state.RenameNoReplace(source, target)
			if kind == missingParent {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing parent: %v", err)
				}
			} else {
				if !errors.Is(err, os.ErrExist) {
					t.Fatalf("existing target: %v", err)
				}

				after, statErr := os.Lstat(target)
				if statErr != nil || !os.SameFile(before, after) {
					t.Fatalf("target replaced: %v", statErr)
				}
			}

			data, err := os.ReadFile(source)
			if err != nil || string(data) != "new" {
				t.Fatalf("source changed: %q, %v", data, err)
			}
		})
	}
}
