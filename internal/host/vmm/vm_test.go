//go:build vm

package vmm

import (
	"context"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRealVMBootAndPersistentData(t *testing.T) { //nolint:paralleltest // One VM test owns the host virtualization resources.
	vmBinary := requiredEnvironment(t, "SBXR_VM_BINARY")
	imageDir := requiredEnvironment(t, "SBXR_IMAGE_DIR")
	libDir := requiredEnvironment(t, "SBXR_LIB_DIR")

	workDir := t.TempDir()
	dataPath := filepath.Join(workDir, "data.ext4")

	dataFile, err := os.OpenFile(dataPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if err := dataFile.Truncate(8 << 30); err != nil {
		_ = dataFile.Close()

		t.Fatal(err)
	}

	if err := dataFile.Close(); err != nil {
		t.Fatal(err)
	}

	first := bootVM(t, vmBinary, imageDir, libDir, dataPath, "first", "sbxr.data_init=blank")
	assertConsole(t, first, "systemd", "SBXR_SYSTEMD_BOOT", "SBXR_ROOT_RO", "SBXR_DATA_WRITTEN")

	if strings.Contains(first, "SBXR_ROOT_RW") {
		t.Fatal("first boot wrote to the read-only root")
	}

	second := bootVM(t, vmBinary, imageDir, libDir, dataPath, "second", "")
	assertConsole(t, second, "systemd", "SBXR_SYSTEMD_BOOT", "SBXR_DATA_PERSISTED")
}

func bootVM(t *testing.T, vmBinary, imageDir, libDir, dataPath, name, cmdline string) string {
	t.Helper()

	consolePath := filepath.Join(t.TempDir(), "console.log")
	cfg := Config{
		LibDir:       libDir,
		Kernel:       filepath.Join(imageDir, "kernel"),
		KernelFormat: imageKernelFormat(),
		Initramfs:    filepath.Join(imageDir, "initramfs.cpio"),
		Cmdline:      cmdline,
		CPUs:         2,
		MemoryMiB:    2048,
		Disks: []Disk{
			{ID: RootBlockID, Path: filepath.Join(imageDir, "root.ext4"), ReadOnly: true},
			{ID: DataBlockID, Path: dataPath, ReadOnly: false},
		},
		NetFD:       -1,
		ConsolePath: consolePath,
	}

	configData, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}

	configPath := filepath.Join(t.TempDir(), name+".json")
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	command := exec.CommandContext(ctx, vmBinary, "__vm", configPath)
	output, runErr := command.CombinedOutput()

	console, readErr := os.ReadFile(consolePath)
	if readErr != nil {
		t.Fatalf("%s boot: read console: %v; sbxr output: %s", name, readErr, output)
	}

	if runErr != nil {
		t.Fatalf("%s boot: sbxr __vm: %v; output: %s; console:\n%s", name, runErr, output, console)
	}

	if ctx.Err() != nil {
		t.Fatalf("%s boot: %v; console:\n%s", name, ctx.Err(), console)
	}

	return string(console)
}

func imageKernelFormat() int {
	if runtime.GOARCH == "arm64" {
		return kernelFormatRaw
	}

	return kernelFormatELF
}

func requiredEnvironment(t *testing.T, name string) string {
	t.Helper()

	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required by the real-VM test", name)
	}

	path, err := filepath.Abs(value)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func assertConsole(t *testing.T, console string, markers ...string) {
	t.Helper()

	for _, marker := range markers {
		if !strings.Contains(console, marker) {
			t.Errorf("console does not contain %q:\n%s", marker, console)
		}
	}
}
