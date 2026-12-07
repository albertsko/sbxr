package vmstore

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/vm"
)

const testRunDir = "/tmp/sbxr-test"

func TestFirstCreateSyncsMissingHierarchy(t *testing.T) {
	t.Parallel()
	base := t.TempDir()

	var synced []string

	store := Store{State: filepath.Join(base, "missing", "state", "sbxr"), Run: testRunDir}
	store.afterSync = func(path string) {
		synced = append(synced, path)
	}

	config := vm.DefaultConfig(
		vm.Image{Ref: "example.test/workload:latest", Digest: "sha256:" + strings.Repeat("a", 64)},
		runtime.GOARCH,
	)
	if err := store.Create("alpha", config, func(string, *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}

	var ancestors []string

	for _, path := range synced {
		if path == base || path == filepath.Join(base, "missing") || path == filepath.Join(base, "missing", "state") {
			ancestors = append(ancestors, path)
		}
	}

	want := []string{filepath.Join(base, "missing", "state"), filepath.Join(base, "missing"), base}
	if !reflect.DeepEqual(ancestors, want) {
		t.Fatalf("new ancestor sync sequence = %v, want %v", ancestors, want)
	}
}

func TestRemoveSyncsBeforeCleanup(t *testing.T) {
	t.Parallel()
	store := Store{State: filepath.Join(t.TempDir(), "state"), Run: testRunDir}

	config := vm.DefaultConfig(
		vm.Image{Ref: "example.test/workload:latest", Digest: "sha256:" + strings.Repeat("a", 64)},
		runtime.GOARCH,
	)
	if err := store.Create("alpha", config, func(string, *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(store.State, "vms")
	hidden := filepath.Join(root, ".alpha.removing")
	syncedBeforeCleanup := false

	store.afterSync = func(path string) {
		if path != root {
			return
		}

		if _, err := os.Stat(hidden); os.IsNotExist(err) {
			return
		}

		if _, err := os.Stat(filepath.Join(root, "alpha")); !os.IsNotExist(err) {
			t.Fatalf("VM remains published during cleanup sync: %v", err)
		}

		for _, file := range []string{"vm.json", "disk.raw"} {
			if _, err := os.Stat(filepath.Join(hidden, file)); err != nil {
				t.Fatalf("cleanup started before parent sync: %v", err)
			}
		}

		syncedBeforeCleanup = true
	}
	if err := store.Remove("alpha"); err != nil {
		t.Fatal(err)
	}

	if !syncedBeforeCleanup {
		t.Fatal("VM was not unpublished and synced before cleanup")
	}
}

func TestLockAcceptsSearchOnlyAncestor(t *testing.T) {
	t.Parallel()
	searchOnly := filepath.Join(t.TempDir(), "search-only")
	store := Store{State: filepath.Join(searchOnly, "state"), Run: testRunDir}

	if err := os.MkdirAll(store.State, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(searchOnly, 0o311); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(searchOnly, 0o700) })

	lock, err := store.Lock("alpha")
	if err != nil {
		t.Fatalf("lock below a search-only ancestor: %v", err)
	}

	_ = lock.Close()
}

func TestLockFailsWhenNewEntryCannotBeSynced(t *testing.T) {
	t.Parallel()
	searchOnly := filepath.Join(t.TempDir(), "search-only")
	store := Store{State: filepath.Join(searchOnly, "state"), Run: testRunDir}

	if err := os.Mkdir(searchOnly, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(searchOnly, 0o311); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(searchOnly, 0o700) })

	if os.Geteuid() == 0 {
		t.Skip("root can open search-only directories")
	}

	lock, err := store.Lock("alpha")
	if err == nil {
		_ = lock.Close()

		t.Fatal("lock succeeded without persisting the new state directory entry")
	}
}

func TestSavePortsPreRenameIdenticalBytes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := Store{State: filepath.Join(root, "state"), Run: testRunDir}
	config := vm.DefaultConfig(vm.Image{Ref: "ports", Digest: "sha256:" + strings.Repeat("a", 64)}, runtime.GOARCH)

	config.DiskGiB = 1
	if err := store.Create("ports", config, func(string, *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}

	lock, err := store.Lock("ports")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	path := filepath.Join(store.State, "vms", "ports", "vm.json")

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	err = store.savePorts("ports", config, func(path string, data []byte) error {
		if string(data) != string(before) {
			t.Fatal("fixture bytes differ")
		}

		dir := filepath.Dir(path)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o700)

		return state.AtomicWrite(path, data)
	})
	if !errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "durability uncertain") {
		t.Fatalf("pre-rename failure incorrectly reported durability: %v", err)
	}

	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("original changed: %q %v", after, err)
	}
}
