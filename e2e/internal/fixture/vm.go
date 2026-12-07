// Package fixture provisions isolated CLI and registry fixtures for accelerated VM tests.
package fixture

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// VM supplies the normal signed executable with private per-test directories.
type VM struct {
	Binary, State string
	Env           []string
}

// NewVM requires virtualization and the ordinary adjacent build payload.
func NewVM(t *testing.T) VM {
	t.Helper()
	vm := NewVMWithoutDaemon(t)
	StartDaemon(t, vm)

	return vm
}

// NewVMWithoutDaemon isolates tests that intentionally omit the daemon.
func NewVMWithoutDaemon(t *testing.T) VM {
	t.Helper()

	if os.Getenv("SBXR_E2E") != "1" {
		t.Skip("set SBXR_E2E=1 for accelerated VM tests")
	}

	if runtime.GOOS == "darwin" {
		output, err := exec.CommandContext(t.Context(), "sysctl", "-n", "kern.hv_support").Output()
		if err != nil {
			t.Fatalf("probe HVF: %v", err)
		}

		if strings.TrimSpace(string(output)) != "1" {
			t.Fatal("HVF unavailable for required accelerated test")
		}
	} else {
		kvm, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err != nil {
			t.Fatalf("KVM unavailable for required accelerated test: %v", err)
		}

		_ = kvm.Close()
	}

	binary, err := filepath.Abs("../../bin/sbxr")
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		binary,
		filepath.Join(filepath.Dir(binary), "libexec", "sbxr", "kernel"),
		filepath.Join(filepath.Dir(binary), "libexec", "sbxr", "initramfs.cpio"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("missing build payload (run mise run build): %v", err)
		}
	}
	//nolint:usetesting // macOS sockaddr_un needs a short private HOME.
	home, err := os.MkdirTemp("/tmp", "sx-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(home) })

	environment := os.Environ()

	for _, item := range []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + home + "/config", "XDG_STATE_HOME=" + home + "/state",
		"XDG_CACHE_HOME=" + home + "/cache", "XDG_RUNTIME_DIR=" + home + "/run",
	} {
		key, _, _ := strings.Cut(item, "=")

		filtered := environment[:0]
		for _, value := range environment {
			if !strings.HasPrefix(value, key+"=") {
				filtered = append(filtered, value)
			}
		}

		environment = filtered
		environment = append(environment, item)
	}

	return VM{Binary: binary, State: home + "/state/sbxr", Env: environment}
}

// Image serves a real layered OCI image. Invalid images fail inside the installer.
func Image(t *testing.T, invalid bool) string {
	t.Helper()

	filename := "installed"
	if invalid {
		filename = "../escape"
	}

	//nolint:exhaustruct_v5 // The image sets only the process metadata needed by this fixture.
	image := buildImage(
		t,
		[]imageFile{{filename, 0o644, []byte("first")}, {filename, 0o644, []byte("last")}},
		v1.Config{Cmd: []string{}},
	)
	ref, _ := publishImage(t, image)

	return ref
}

// Command runs the public CLI with a bounded lifetime and isolated roots.
func (vm VM) Command(t *testing.T, args ...string) (string, error) {
	t.Helper()

	return vm.commandWithTimeout(t, time.Minute, args...)
}

func (vm VM) commandWithTimeout(t *testing.T, timeout time.Duration, args ...string) (string, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()

	// #nosec G204 -- VM.Binary is the normal build artifact, arguments come from tests.
	command := exec.CommandContext(ctx, vm.Binary, args...)
	command.Env = vm.Env
	output, err := command.CombinedOutput()

	return string(output), err
}

// MustRun requires a successful public command.
func (vm VM) MustRun(t *testing.T, args ...string) string {
	t.Helper()

	output, err := vm.Command(t, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, output)
	}

	return output
}

// StopOnCleanup reaps this test's VM even after an assertion fails.
func (vm VM) StopOnCleanup(t *testing.T, name string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()

		// #nosec G204 -- VM.Binary is the normal build artifact, arguments come from tests.
		command := exec.CommandContext(ctx, vm.Binary, "vm", "stop", name, "--force")
		command.Env = vm.Env
		_ = command.Run()
	})
}
