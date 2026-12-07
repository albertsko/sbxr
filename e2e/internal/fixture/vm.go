// Package fixture provisions isolated CLI and registry fixtures for accelerated VM tests.
package fixture

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// VM supplies the normal signed executable with private per-test directories.
type VM struct {
	Binary, State string
	Env           []string
}

// NewVM requires virtualization and the ordinary adjacent build payload.
func NewVM(t *testing.T) VM {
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

	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)

	image := empty.Image

	for _, content := range []string{"first", "last"} {
		var data bytes.Buffer

		archive := tar.NewWriter(&data)

		filename := "installed"
		if invalid {
			filename = "../escape"
		}

		//nolint:exhaustruct_v5 // The fixture uses a regular file with default ownership and timestamps.
		header := &tar.Header{Name: filename, Mode: 0o644, Size: int64(len(content))}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}

		if _, err := io.WriteString(archive, content); err != nil {
			t.Fatal(err)
		}

		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}

		layer, err := tarball.LayerFromOpener(
			func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data.Bytes())), nil },
		)
		if err != nil {
			t.Fatal(err)
		}

		image, err = mutate.AppendLayers(image, layer)
		if err != nil {
			t.Fatal(err)
		}
	}

	config, err := image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}

	config.Architecture, config.OS = runtime.GOARCH, "linux"
	config.Config.Cmd = []string{}

	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		t.Fatal(err)
	}

	ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://") + "/fixture:latest")
	if err != nil {
		t.Fatal(err)
	}

	if err := remote.Write(ref, image, remote.WithContext(t.Context())); err != nil {
		t.Fatal(err)
	}

	return ref.Name()
}

// Command runs the public CLI with a bounded lifetime and isolated roots.
func (vm VM) Command(t *testing.T, args ...string) (string, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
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
