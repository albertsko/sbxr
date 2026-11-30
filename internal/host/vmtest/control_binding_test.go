//go:build vm

package vmtest

import (
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
)

func TestHostControlBinding(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name:     "control-binding",
		dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"),
		cmdline:  dataInitCmdline,
	})

	info := waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	token := guestclient.NewControlToken()
	if err := vm.client.BindControl(t.Context(), "wrong-boot", token); err == nil {
		t.Fatal("control binding accepted the wrong boot")
	}

	capabilities, err := vm.client.BindControlCapabilities(t.Context(), info.BootID, token)
	if err != nil || !capabilities.DockerInputFrames {
		t.Fatalf("guest Docker input frames = %t, bind error = %v", capabilities.DockerInputFrames, err)
	}

	for range 2 {
		if err := vm.client.BindControl(t.Context(), info.BootID, token); err != nil {
			t.Fatal(err)
		}
	}

	if err := vm.client.BindControl(t.Context(), info.BootID, guestclient.NewControlToken()); err == nil {
		t.Fatal("control binding replaced an existing token")
	}

	if _, err := vm.client.ClockSample(t.Context(), info.BootID, guestclient.NewControlToken()); err == nil {
		t.Fatal("clock sample accepted an unbound token")
	}

	sample, err := vm.client.ClockSample(t.Context(), info.BootID, token)
	if err != nil || sample.Before(time.Unix(0, 0)) {
		t.Fatalf("authenticated guest clock sample = %s, %v", sample, err)
	}

	t.Log(requireGuestCommand(t, vm, `timeout 20 /usr/libexec/sbxr/vm-probe check-local-binding`))

	if err := vm.client.BindControl(t.Context(), info.BootID, token); err != nil {
		t.Fatal(err)
	}
}
