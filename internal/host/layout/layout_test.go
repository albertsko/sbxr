package layout

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const payloadKernel = "kernel"

func TestDevelopmentGuestOverride(t *testing.T) {
	t.Parallel()
	executable, libDir := writeInstall(t, libkrunNameForTest())
	guestDir := t.TempDir()
	writePayloads(t, guestDir, libkrunNameForTest())

	got, err := findDevelopment(executable, runtime.GOOS, guestDir)
	if err != nil {
		t.Fatal(err)
	}

	if got.Kernel != filepath.Join(guestDir, "kernel") ||
		got.Initramfs != filepath.Join(resolvedPath(t, libDir), "initramfs.cpio") {
		t.Fatalf("dev override replaced host files or missed guest: %+v", got)
	}
}

func TestReleaseHostLayout(t *testing.T) {
	t.Parallel()

	executable, libDir := writeInstall(t, libkrunNameForTest())
	for _, name := range []string{"kernel", "root.ext4", "manifest.json"} {
		if err := os.Remove(filepath.Join(libDir, name)); err != nil {
			t.Fatal(err)
		}
	}

	got, err := findHostFromExecutable(executable, runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}

	if got.Kernel != "" || got.RootImage != "" || got.Manifest != "" {
		t.Fatalf("release host lookup returned guest paths: %+v", got)
	}

	if got.Initramfs != filepath.Join(resolvedPath(t, libDir), "initramfs.cpio") {
		t.Fatalf("initramfs not host-owned: %+v", got)
	}
}

func TestFindFromExecutable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		goos    string
		libName string
	}{
		{goos: "darwin", libName: "libkrun.1.dylib"},
		{goos: "linux", libName: "libkrun.so.1"},
	}
	for _, tt := range tests {
		t.Run(tt.goos, func(t *testing.T) {
			t.Parallel()

			executable, libDir := writeInstall(t, tt.libName)
			libDir = resolvedPath(t, libDir)

			got, err := findFromExecutable(executable, tt.goos)
			if err != nil {
				t.Fatal(err)
			}

			if got.LibDir != libDir {
				t.Errorf("LibDir = %q, want %q", got.LibDir, libDir)
			}

			if got.Libkrun != filepath.Join(libDir, tt.libName) {
				t.Errorf("Libkrun = %q, want a path below %q", got.Libkrun, libDir)
			}

			for name, path := range map[string]string{
				payloadKernel: got.Kernel,
				"initramfs":   got.Initramfs,
				"root image":  got.RootImage,
				"manifest":    got.Manifest,
			} {
				if !filepath.IsAbs(path) {
					t.Errorf("%s path %q is not absolute", name, path)
				}
			}
		})
	}
}

func TestFindFromHomebrewSymlink(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_LAYOUT_SUBPROCESS") == "1" {
		testFindFromHomebrewSymlinkSubprocess(t)
		return
	}

	root := t.TempDir()
	versioned := filepath.Join(root, "Cellar", "sbxr", "1.2.3")
	libDir := filepath.Join(versioned, "libexec", "sbxr")
	writePayloads(t, libDir, libkrunNameForTest())
	libDir = resolvedPath(t, libDir)

	currentExecutable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	executable := filepath.Join(versioned, "bin", "sbxr")
	copyFile(t, currentExecutable, executable, 0o755)

	linkedExecutable := filepath.Join(root, "bin", "sbxr")
	if err := os.MkdirAll(filepath.Dir(linkedExecutable), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(filepath.Join("..", "Cellar", "sbxr", "1.2.3", "bin", "sbxr"), linkedExecutable); err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(t.Context(), linkedExecutable, "-test.run=^TestFindFromHomebrewSymlink$")

	cmd.Env = append(os.Environ(),
		"SBXR_LAYOUT_SUBPROCESS=1",
		"SBXR_LAYOUT_EXPECT="+libDir,
	)

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run symlinked test executable: %v\n%s", err, output)
	}
}

func TestFindRejectsMissingPayload(t *testing.T) {
	t.Parallel()

	executable, libDir := writeInstall(t, libkrunNameForTest())
	if err := os.Remove(filepath.Join(libDir, "root.ext4")); err != nil {
		t.Fatal(err)
	}

	_, err := findFromExecutable(executable, runtime.GOOS)
	if err == nil || !strings.Contains(err.Error(), "root image") {
		t.Fatalf("findFromExecutable() error = %v, want missing root image", err)
	}
}

func TestFindRejectsMissingManifest(t *testing.T) {
	t.Parallel()

	executable, libDir := writeInstall(t, libkrunNameForTest())
	if err := os.Remove(filepath.Join(libDir, "manifest.json")); err != nil {
		t.Fatal(err)
	}

	_, err := findFromExecutable(executable, runtime.GOOS)
	if err == nil || !strings.Contains(err.Error(), "manifest") {
		t.Fatalf("findFromExecutable() error = %v, want missing manifest", err)
	}
}

func testFindFromHomebrewSymlinkSubprocess(t *testing.T) {
	t.Helper()

	got, err := Find()
	if err != nil {
		t.Fatal(err)
	}

	want := os.Getenv("SBXR_LAYOUT_EXPECT")
	if got.LibDir != want {
		t.Fatalf("Find().LibDir = %q, want %q", got.LibDir, want)
	}
}

func writeInstall(t *testing.T, libName string) (string, string) {
	t.Helper()

	root := t.TempDir()

	executable := filepath.Join(root, "prefix", "bin", "sbxr")
	if err := os.MkdirAll(filepath.Dir(executable), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(executable, []byte("executable"), 0o755); err != nil {
		t.Fatal(err)
	}

	libDir := filepath.Join(root, "prefix", "libexec", "sbxr")
	writePayloads(t, libDir, libName)

	return executable, libDir
}

func writePayloads(t *testing.T, libDir, libName string) {
	t.Helper()

	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}

	files := map[string]string{
		libName:          "libkrun",
		payloadKernel:    payloadKernel,
		"initramfs.cpio": "initramfs",
		"root.ext4":      "root",
		"manifest.json":  "{}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(libDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func copyFile(t *testing.T, source, destination string, mode os.FileMode) {
	t.Helper()

	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(destination, data, mode); err != nil {
		t.Fatal(err)
	}
}

func resolvedPath(t *testing.T, path string) string {
	t.Helper()

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}

	return resolved
}

func libkrunNameForTest() string {
	if runtime.GOOS == "darwin" {
		return "libkrun.1.dylib"
	}

	return "libkrun.so.1"
}
