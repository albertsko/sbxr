//go:build vm

package vmtest

import (
	"context"
	"testing"
	"time"
)

func TestVMInfo(t *testing.T) { //nolint:paralleltest // This test boots and shuts down its own VM.
	dir := shortVMTempDir(t)
	vm := startVM(t, loadEnvironment(t), vmOptions{
		name: "info", dataPath: createDataDisk(t, dir, "data.ext4"), cmdline: dataInitCmdline,
	})
	info := waitForGuest(t, vm)

	if info.BootID == "" || info.KernelRelease == "" || info.SystemdState == "" {
		t.Fatalf("incomplete guest info: %#v", info)
	}

	if !info.DockerReady {
		t.Fatalf("Docker is not ready: %#v", info)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	if err := vm.client.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	waitForVMExit(ctx, t, vm)
}
