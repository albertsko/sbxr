//go:build vm

package vmtest

import (
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

//nolint:paralleltest // One VM owns the virtualization resources.
func TestIdleAfterHealthyBuildInventories(
	t *testing.T,
) {
	dir := shortVMTempDir(t)
	vm := startVM(t, loadEnvironment(t), vmOptions{
		name: "proof-solves", cmdline: dataInitCmdline, dataPath: createDataDisk(t, dir, "data.ext4"),
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	// A create event witnesses the subscription. The stopped container does not run work.
	requireGuestCommand(t, vm, `set -eu
export DOCKER_HOST=unix:///run/sbxr/dockerd.sock
tar -C /usr/libexec/sbxr -cf - vm-probe | docker import - proof-solves:local >/dev/null
docker create --network=none proof-solves:local /vm-probe payload >/dev/null`)
	waitForActivity(t, vm, func(a guestapi.GuestActivity) bool {
		return a.Counts == (guestapi.GuestCounts{}) && a.Complete && a.Reason == ""
	})
}
