package vm_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
)

func TestInstallLayers(t *testing.T) {
	t.Parallel()

	host := fixture.NewVM(t)
	for _, tc := range []struct {
		name    string
		invalid bool
	}{{"installed", false}, {"failed", true}} {
		ref := fixture.Image(t, tc.invalid)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		command := exec.CommandContext(
			ctx,
			host.Binary,
			"vm",
			"create",
			tc.name,
			"--image",
			ref,
			"--disk-gib",
			"1",
			"--memory-mib",
			"256",
		)
		command.Env = host.Env
		output, err := command.CombinedOutput()

		cancel()

		if (err != nil) != tc.invalid {
			t.Fatalf("create %s: %v\n%s", tc.name, err, output)
		}

		path := filepath.Join(host.State, "vms", tc.name)
		if tc.invalid {
			if !strings.Contains(string(output), "escaping layer name") {
				t.Fatalf("unexpected install failure: %s", output)
			}

			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("failed create published directory: %v", err)
			}

			continue
		}

		if _, err := os.Stat(filepath.Join(path, "vm.json")); err != nil {
			t.Fatal(err)
		}

		file, err := os.Open(filepath.Join(path, "disk.raw"))
		if err != nil {
			t.Fatal(err)
		}

		var magic [2]byte

		_, err = file.ReadAt(magic[:], 0x438)
		file.Close()

		if err != nil || magic != [2]byte{0x53, 0xef} {
			t.Fatalf("ext4 magic = %x, %v", magic, err)
		}

		disk, err := os.Stat(filepath.Join(path, "disk.raw"))
		if err != nil {
			t.Fatal(err)
		}

		stat, ok := disk.Sys().(*syscall.Stat_t)
		if !ok || disk.Size() != 1<<30 || stat.Blocks*512 >= disk.Size() {
			t.Fatalf("disk is not sparse: %+v", disk)
		}

		t.Logf("installed disk: logical=%d allocated=%d", disk.Size(), stat.Blocks*512)
	}
}

func TestInstalledMetadataAcrossRestart(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.MetadataImage(t)
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "metadata", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "metadata")

	for range 2 {
		host.MustRun(t, "vm", "start", "metadata")

		output := host.MustRun(t, "vm", "exec", "metadata", "--", "/workload", "metadata")
		if !strings.Contains(output, "METADATA OK") {
			t.Fatalf("metadata: %s", output)
		}

		host.MustRun(t, "vm", "stop", "metadata")
	}
}
