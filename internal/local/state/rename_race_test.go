package state_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/state"
)

func TestArchiveRenameHelper(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_RENAME_HELPER") != "1" {
		return
	}

	ready := os.NewFile(3, "ready")
	if _, err := ready.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}

	ready.Close()

	var gate [1]byte
	if _, err := io.ReadFull(os.Stdin, gate[:]); err != nil {
		t.Fatal(err)
	}

	err := state.RenameNoReplace(os.Getenv("SBXR_RENAME_SOURCE"), os.Getenv("SBXR_RENAME_TARGET"))
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("publication replaced contender or lost collision: %v", err)
	}
}

func TestArchiveConcurrentPublication(t *testing.T) {
	const (
		emptyDirectory = "empty directory"
		symbolicLink   = "symbolic link"
	)

	t.Parallel()

	for _, kind := range []string{"file", emptyDirectory, symbolicLink} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			source, target := filepath.Join(root, "source"), filepath.Join(root, "target")

			dataPath := source
			if kind == emptyDirectory {
				if err := os.Mkdir(source, 0o700); err != nil {
					t.Fatal(err)
				}

				dataPath = filepath.Join(source, "complete")
			}

			if err := os.WriteFile(dataPath, []byte("source"), 0o600); err != nil {
				t.Fatal(err)
			}

			ready, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer ready.Close()
			defer writer.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()

			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestArchiveRenameHelper$")

			command.Env = append(os.Environ(), "SBXR_RENAME_HELPER=1", "SBXR_RENAME_SOURCE="+source,
				"SBXR_RENAME_TARGET="+target)
			command.ExtraFiles = []*os.File{writer}

			var output bytes.Buffer

			command.Stdout, command.Stderr = &output, &output

			gate, err := command.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Close()

			if err := command.Start(); err != nil {
				t.Fatal(err)
			}

			defer func() { _ = command.Process.Kill(); _ = command.Wait() }()

			writer.Close()

			if err := ready.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}

			var signal [1]byte
			if _, err := io.ReadFull(ready, signal[:]); err != nil {
				t.Fatal(err)
			}

			switch kind {
			case "file":
				if err := os.WriteFile(target, []byte("winner"), 0o600); err != nil {
					t.Fatal(err)
				}
			case emptyDirectory:
				if err := os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
			case symbolicLink:
				if err := os.Symlink("outside", target); err != nil {
					t.Fatal(err)
				}
			}

			before, err := os.Lstat(target)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := gate.Write([]byte{1}); err != nil {
				t.Fatal(err)
			}

			if err := command.Wait(); err != nil {
				t.Fatalf("rename child: %v\n%s", err, &output)
			}

			after, err := os.Lstat(target)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("contender replaced: %v", err)
			}

			data, err := os.ReadFile(dataPath)
			if err != nil || string(data) != "source" {
				t.Fatalf("source consumed on collision: %q %v", data, err)
			}
		})
	}
}
