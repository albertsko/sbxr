//go:build vm

package vmtest

import (
	"testing"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestEmptyBuildHistoryCannotAuthorizeIdle(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	dir := shortVMTempDir(t)
	vm := startVM(t, loadEnvironment(t), vmOptions{
		name: "proof-solves", cmdline: dataInitCmdline, dataPath: createDataDisk(t, dir, "data.ext4"),
	})

	info := waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	token := guestclient.NewControlToken()
	if err := vm.client.BindControl(t.Context(), info.BootID, token); err != nil {
		t.Fatal(err)
	}

	// A create event witnesses the subscription. The stopped container does not run work.
	requireGuestCommand(t, vm, `set -eu
export DOCKER_HOST=unix:///run/sbxr/dockerd.sock
tar -C /usr/libexec/sbxr -cf - vm-probe | docker import - proof-solves:local >/dev/null
docker create --network=none proof-solves:local /vm-probe payload >/dev/null`)
	settled := waitForActivity(t, vm, func(a guestapi.GuestActivity) bool {
		return a.Counts == (guestapi.GuestCounts{}) && !a.Complete && a.Reason == "internal_solve_inventory_unavailable"
	})
	_, err := vm.client.PrepareIdleStop(t.Context(), fenceIdentity(settled), token)
	requireFenceRejection(t, err, "idle_unavailable")
}
