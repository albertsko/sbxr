package trust

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestBundleModesIgnoreProcessUmask runs without t.Parallel because the umask is process-wide.
//
//nolint:paralleltest // Changes the process umask.
func TestBundleModesIgnoreProcessUmask(t *testing.T) {
	previous := syscall.Umask(0o077)

	t.Cleanup(func() { syscall.Umask(previous) })

	stateDir := t.TempDir()
	firstCA := testCertificate(t, "vm-one", 11)
	secondCA := testCertificate(t, "vm-two", 12)
	roots := testCertificate(t, "image-roots", 13)
	manager := newStateTestManager(stateDir, firstCA)

	const token = "44444444444444444444444444444444"
	if err := manager.createBundle(token, roots, manager.snapshot); err != nil {
		t.Fatal(err)
	}

	manager.containers["container-one"] = bundleRecord{Token: token, Generation: 1}
	if err := manager.persist(); err != nil {
		t.Fatal(err)
	}

	bundlePath := manager.bundlePath(token)
	assertBundleModes(t, bundlePath, "1")

	if _, err := manager.Update(t.Context(), Snapshot{Generation: 2, CAPEM: secondCA, Inject: true}); err != nil {
		t.Fatal(err)
	}

	assertBundleModes(t, bundlePath, "1", "2")
}

// TestNewRepairsNarrowBundleModes runs without t.Parallel because the umask is process-wide.
//
//nolint:paralleltest // Changes the process umask.
func TestNewRepairsNarrowBundleModes(t *testing.T) {
	previous := syscall.Umask(0o077)

	t.Cleanup(func() { syscall.Umask(previous) })

	stateDir := t.TempDir()
	ca := testCertificate(t, "vm-one", 14)
	roots := testCertificate(t, "image-roots", 15)
	manager := newStateTestManager(stateDir, ca)

	const token = "55555555555555555555555555555555"
	if err := manager.createBundle(token, roots, manager.snapshot); err != nil {
		t.Fatal(err)
	}

	manager.containers["container-one"] = bundleRecord{Token: token, Generation: 1}
	if err := manager.persist(); err != nil {
		t.Fatal(err)
	}

	// Reproduce a bundle written by v0.1.2 under the guest proxy's UMask=0007.
	bundlePath := manager.bundlePath(token)
	for path, mode := range map[string]fs.FileMode{
		bundlePath:                                                     0o750,
		filepath.Join(bundlePath, "generations"):                       0o750,
		filepath.Join(bundlePath, "generations", "1"):                  0o750,
		filepath.Join(bundlePath, "generations", "1", "ca.pem"):        0o440,
		filepath.Join(bundlePath, "generations", "1", "ca-bundle.pem"): 0o440,
	} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}

	restarted, err := New(testOptions(stateDir, ca))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := restarted.Report("container-one"); err != nil {
		t.Fatal(err)
	}

	assertBundleModes(t, bundlePath, "1")
}

// TestNewToleratesInterruptedRotation runs without t.Parallel because the umask is process-wide.
//
//nolint:paralleltest // Changes the process umask.
func TestNewToleratesInterruptedRotation(t *testing.T) {
	previous := syscall.Umask(0o077)

	t.Cleanup(func() { syscall.Umask(previous) })

	stateDir := t.TempDir()
	ca := testCertificate(t, "vm-one", 16)
	roots := testCertificate(t, "image-roots", 17)
	manager := newStateTestManager(stateDir, ca)

	const token = "66666666666666666666666666666666"
	if err := manager.createBundle(token, roots, manager.snapshot); err != nil {
		t.Fatal(err)
	}

	manager.containers["container-one"] = bundleRecord{Token: token, Generation: 1}
	if err := manager.persist(); err != nil {
		t.Fatal(err)
	}

	// A rotation stopped after creating generation 2 and writing only ca.pem; current still selects generation 1.
	bundlePath := manager.bundlePath(token)

	staged := filepath.Join(bundlePath, "generations", "2")
	if err := os.Mkdir(staged, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(staged, "ca.pem"), ca, 0o400); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(filepath.Join(bundlePath, "generations", "1", "ca-bundle.pem"), 0o440); err != nil {
		t.Fatal(err)
	}

	if _, err := New(testOptions(stateDir, ca)); err != nil {
		t.Fatalf("New() after an interrupted rotation: %v", err)
	}

	assertBundleModes(t, bundlePath, "1")

	for path, mode := range map[string]fs.FileMode{staged: 0o755, filepath.Join(staged, "ca.pem"): 0o444} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}

		if info.Mode().Perm() != mode {
			t.Errorf("mode of staged %s = %#o, want %#o", filepath.Base(path), info.Mode().Perm(), mode)
		}
	}
}

func TestSetPublicModeRefusesSymlink(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "target")

	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	if err := setPublicMode(link, 0o444); err == nil {
		t.Fatal("setPublicMode followed a symlink")
	}

	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Fatalf("symlink target mode = %#o, want 0600", info.Mode().Perm())
	}
}

func testOptions(stateDir string, mozillaPEM []byte) Options {
	return Options{
		StateDir:   stateDir,
		MozillaPEM: mozillaPEM,
		Inspect: func(context.Context, string) (Image, error) {
			return Image{}, nil
		},
		Roots: func(context.Context, string, []string) ([]byte, bool, error) {
			return nil, false, nil
		},
	}
}

func assertBundleModes(t *testing.T, bundlePath string, generations ...string) {
	t.Helper()

	want := map[string]fs.FileMode{
		bundlePath:                               0o755,
		filepath.Join(bundlePath, "generations"): 0o755,
		filepath.Join(bundlePath, "roots.pem"):   0o600,
	}
	for _, generation := range generations {
		generationPath := filepath.Join(bundlePath, "generations", generation)
		want[generationPath] = 0o755
		want[filepath.Join(generationPath, "ca.pem")] = 0o444
		want[filepath.Join(generationPath, "ca-bundle.pem")] = 0o444
	}

	for path, mode := range want {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}

		if got := info.Mode().Perm(); got != mode {
			rel, _ := filepath.Rel(bundlePath, path)
			t.Errorf("mode of %s = %#o, want %#o", rel, got, mode)
		}
	}
}
