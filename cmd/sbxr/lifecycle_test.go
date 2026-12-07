package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

func TestListEmptyJSONSucceeds(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	var output bytes.Buffer

	err := run([]string{"vm", "ls", "--json"}, &output, io.Discard)
	if err != nil || strings.TrimSpace(output.String()) != "[]" {
		t.Fatalf("empty list: error=%v output=%q", err, output.String())
	}
}

func TestListTableHeaderAndRows(t *testing.T) {
	//nolint:usetesting // macOS Unix sockets require a short isolated HOME.
	root, err := os.MkdirTemp("/tmp", "sx-table-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "run"))
	store := vmstore.Store{State: filepath.Join(root, "state", "sbxr"), Run: filepath.Join(root, "run", "sbxr")}

	config := vm.DefaultConfig(vm.Image{Ref: "fixture", Digest: "sha256:" + strings.Repeat("a", 64)}, runtime.GOARCH)

	config.DiskGiB = 1
	for _, name := range []string{"zebra", "alpha"} {
		config.Autostart = name == "alpha"
		if err := store.Create(name, config, func(string, *os.File) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}

	var output bytes.Buffer
	if err := run([]string{"vm", "ls"}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(output.String()), "\n")

	want := []string{
		"NAME STATE WORKLOAD AUTOSTART IMAGE PORTS",
		"alpha stopped none true fixture",
		"zebra stopped none false fixture",
	}
	if len(lines) != len(want) {
		t.Fatalf("table=%q", output.String())
	}

	for index, line := range lines {
		if got := strings.Join(strings.Fields(line), " "); got != want[index] {
			t.Fatalf("row %d=%q want=%q", index, got, want[index])
		}
	}
}
