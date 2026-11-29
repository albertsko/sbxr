//go:build vm

package vmtest

import (
	"testing"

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

	for range 2 {
		if err := vm.client.BindControl(t.Context(), info.BootID, token); err != nil {
			t.Fatal(err)
		}
	}

	if err := vm.client.BindControl(t.Context(), info.BootID, guestclient.NewControlToken()); err == nil {
		t.Fatal("control binding replaced an existing token")
	}

	t.Log(requireGuestCommand(t, vm, `timeout 20 /usr/libexec/sbxr/vm-probe check-local-binding`))

	if err := vm.client.BindControl(t.Context(), info.BootID, token); err != nil {
		t.Fatal(err)
	}
}
