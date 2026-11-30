//go:build vm

package vmtest

import (
	"testing"
	"time"
)

func TestPrivateEnginePeerInventory(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name: "peer-inventory", dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"), cmdline: dataInitCmdline,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	waitForEnginePeers(t, vm, 0)
	requireGuestCommand(t, vm, `set -eu
if command -v curl >/dev/null; then
    nohup setsid curl --unix-socket /run/sbxr/dockerd.sock http://localhost/events </dev/null >/dev/null 2>&1 &
else
    nohup setsid docker --host unix:///run/sbxr/dockerd.sock events </dev/null >/dev/null 2>&1 &
fi
echo "$!" >/tmp/peer-pid`)
	waitForEnginePeers(t, vm, 1)
	requireGuestCommand(t, vm, `kill "$(cat /tmp/peer-pid)"`)
	waitForEnginePeers(t, vm, 0)
}

func waitForEnginePeers(t *testing.T, vm *runningVM, want uint32) {
	t.Helper()

	until := time.Now().Add(8 * time.Second)

	for {
		count, err := vm.client.EnginePeers(t.Context())
		if err == nil && count == want {
			return
		}

		if time.Now().After(until) {
			t.Fatalf("direct engine peers = %d, %v; want %d", count, err, want)
		}

		time.Sleep(50 * time.Millisecond)
	}
}
