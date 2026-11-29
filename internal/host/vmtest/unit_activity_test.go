//go:build vm

package vmtest

import (
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestGuestUnitActivity(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name: "unit-activity", dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"), cmdline: dataInitCmdline,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	initial := waitForUnits(t, vm, func(guestapi.UnitActivity) bool { return true })
	requireGuestCommand(t, vm, `systemd-run --quiet --unit=sbxr-unit-test /usr/bin/sleep 60
systemd-run --quiet --unit=sbxr-timer-test --on-active=30s /usr/bin/docker ps`)
	waitForUnits(t, vm, func(obs guestapi.UnitActivity) bool { return obs.Transient >= initial.Transient+2 })
	requireGuestCommand(t, vm, `set -eu
systemctl stop sbxr-timer-test.timer sbxr-unit-test.service
mkdir -p /etc/systemd/system/sbxr-vm-ready.service.d
printf '[Service]\nRemainAfterExit=yes\n' >/etc/systemd/system/sbxr-vm-ready.service.d/a2.conf
systemctl daemon-reload
systemctl restart sbxr-vm-ready.service
systemctl is-active --quiet sbxr-vm-ready.service`)
	waitForUnits(t, vm, func(obs guestapi.UnitActivity) bool { return obs.Changed > initial.Changed })
	requireGuestCommand(t, vm, `set -eu
printf '\n# edited after load\n' >>/etc/systemd/system/sbxr-vm-ready.service.d/a2.conf
test "$(systemctl show --value -p NeedDaemonReload sbxr-vm-ready.service)" = yes`)
	waitForUnits(t, vm, func(obs guestapi.UnitActivity) bool { return obs.Pending > initial.Pending })
}

func waitForUnits(t *testing.T, vm *runningVM, accept func(guestapi.UnitActivity) bool) guestapi.UnitActivity {
	t.Helper()

	deadline := time.Now().Add(8 * time.Second)

	for {
		obs, err := vm.client.UnitActivity(t.Context())
		if err == nil && accept(obs) {
			return obs
		}

		if time.Now().After(deadline) {
			t.Fatalf("unit observation = %+v, %v; journal: %s", obs, err,
				requireGuestCommand(t, vm, `journalctl -b -u sbxr-guest.service --no-pager -n 8`))
		}

		time.Sleep(50 * time.Millisecond)
	}
}
