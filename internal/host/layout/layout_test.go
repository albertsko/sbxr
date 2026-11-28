package layout

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const payloadKernel = "kernel"

func TestFindFromExecutable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		goos       string
		libName    string
		format     string
		wantFormat int
	}{
		{name: "darwin raw", goos: "darwin", libName: "libkrun.1.dylib", format: "raw", wantFormat: KernelFormatRaw},
		{name: "linux ELF", goos: "linux", libName: "libkrun.so.1", format: "elf", wantFormat: KernelFormatELF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			executable, libDir := writeInstall(t, tt.libName, tt.format)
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

			if got.KernelFormat != tt.wantFormat {
				t.Errorf("KernelFormat = %d, want %d", got.KernelFormat, tt.wantFormat)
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
	writePayloads(t, libDir, libkrunNameForTest(), kernelFormatForTest())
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

	executable, libDir := writeInstall(t, libkrunNameForTest(), kernelFormatForTest())
	if err := os.Remove(filepath.Join(libDir, "root.ext4")); err != nil {
		t.Fatal(err)
	}

	_, err := findFromExecutable(executable, runtime.GOOS)
	if err == nil || !strings.Contains(err.Error(), "root image") {
		t.Fatalf("findFromExecutable() error = %v, want missing root image", err)
	}
}

func TestFindRejectsUnknownKernelFormat(t *testing.T) {
	t.Parallel()

	executable, libDir := writeInstall(t, libkrunNameForTest(), "pe")

	_, err := findFromExecutable(executable, runtime.GOOS)
	if err == nil || !strings.Contains(err.Error(), `unknown kernel format "pe"`) {
		t.Fatalf("findFromExecutable() error = %v, want unknown kernel format", err)
	}

	if _, statErr := os.Stat(filepath.Join(libDir, "manifest.json")); statErr != nil {
		t.Fatal(statErr)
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

func writeInstall(t *testing.T, libName, format string) (string, string) {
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
	writePayloads(t, libDir, libName, format)

	return executable, libDir
}

func writePayloads(t *testing.T, libDir, libName, format string) {
	t.Helper()

	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}

	files := map[string]string{
		libName:          "libkrun",
		payloadKernel:    payloadKernel,
		"initramfs.cpio": "initramfs",
		"root.ext4":      "root",
		"manifest.json":  fmt.Sprintf("{\"kernel_format\":%q}\n", format),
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

func kernelFormatForTest() string {
	if runtime.GOARCH == "arm64" {
		return "raw"
	}

	return "elf"
}
