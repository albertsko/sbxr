package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/host/vm"
)

func TestBundledAt(t *testing.T) {
	t.Parallel()

	host, err := vm.Native()
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	prefix := filepath.Join(root, "Cellar", "sbxr", "1")
	bin := filepath.Join(prefix, "bin")

	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}

	exe := filepath.Join(bin, "sbxr")
	if err := os.WriteFile(exe, nil, 0o700); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(root, "sbxr")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{bin, filepath.Join(prefix, "libexec", "sbxr")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		files, err := bundledAt(link)
		if err != nil {
			t.Fatal(err)
		}

		if files.check() == nil {
			t.Fatalf("accepted incomplete bundle in %s", dir)
		}

		for _, name := range []string{host.Kernel, "initramfs.cpio", host.Library} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("component"), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		if err := files.check(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEndpointIsolation(t *testing.T) {
	t.Parallel()

	name := strings.Repeat("a", 63)
	dir := endpointDir(t.TempDir())

	path := endpoint(dir, name)
	if len(path+".guest") >= 104 {
		t.Fatalf("socket path exceeds Darwin limit: %s", path)
	}

	if path == endpoint(dir, "b") || path == endpoint(endpointDir(t.TempDir()), name) {
		t.Fatal("VMs or state directories share an endpoint")
	}
}

func TestPrivateRuntimeDirectory(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "runtime")
	for range 2 {
		if err := ensurePrivate(dir); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink(dir, dir+".link"); err != nil {
		t.Fatal(err)
	}

	if ensurePrivate(dir+".link") == nil {
		t.Fatal("accepted symlink")
	}

	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if ensurePrivate(dir) == nil {
		t.Fatal("accepted public directory")
	}
}
