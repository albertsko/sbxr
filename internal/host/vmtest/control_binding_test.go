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
	if err != nil {
		t.Fatal("guest rejected capability binding")
	}

	if !capabilities.DockerInputFrames {
		t.Fatal("guest did not advertise Docker input frames")
	}

	for range 2 {
		if err := vm.client.BindControl(t.Context(), info.BootID, token); err != nil {
			t.Fatal("guest rejected repeated binding")
		}
	}

	if err := vm.client.BindControl(t.Context(), info.BootID, guestclient.NewControlToken()); err == nil {
		t.Fatal("control binding replaced an existing token")
	}

	if _, err := vm.client.ClockSample(t.Context(), info.BootID, guestclient.NewControlToken()); err == nil {
		t.Fatal("clock sample accepted an unbound token")
	}

	sample, err := vm.client.ClockSample(t.Context(), info.BootID, token)
	if err != nil {
		t.Fatal("guest rejected authenticated clock sample")
	}

	if sample.Before(time.Unix(0, 0)) {
		t.Fatal("guest clock sample predates the Unix epoch")
	}

	t.Log(requireGuestCommand(t, vm, `timeout 20 /usr/libexec/sbxr/vm-probe check-local-binding`))

	if err := vm.client.BindControl(t.Context(), info.BootID, token); err != nil {
		t.Fatal("guest rejected binding after local probe")
	}
}
