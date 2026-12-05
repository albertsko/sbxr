//go:build vm

package vmtest

import (
	"path/filepath"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

//nolint:paralleltest // One VM owns the virtualization resources.
func TestInventoryAfterEventSubscription(
	t *testing.T,
) {
	dir := shortVMTempDir(t)
	host := filepath.Join(dir, guestapi.HostSocketName)
	startTrustVMHost(t, host)

	vm := startVM(t, loadEnvironment(t), vmOptions{
		name: "proof-events", cmdline: dataInitCmdline, dataPath: createDataDisk(t, dir, "data.ext4"), hostSocket: host,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	// The replacement observer never receives a live start event for this container.
	requireGuestCommand(t, vm, `set -eu
systemctl stop sbxr-docker-proxy.service
export DOCKER_HOST=unix:///run/sbxr/dockerd.sock
tar -C /usr/libexec/sbxr -cf - vm-probe | docker import - proof-events:local >/dev/null
docker run -d --network=none proof-events:local /vm-probe listen 127.0.0.1:34002
systemctl start sbxr-docker-proxy.service`)

	waitForActivity(t, vm, func(a guestapi.GuestActivity) bool {
		return a.Counts.Containers == 1 && a.Reason == "public_history_unavailable"
	})
}
