//go:build vm

package vmtest

import "testing"

// TestGuestUnitBaseline checks whether an image unit name identifies its effective definition.
func TestGuestUnitBaseline(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name:     "unit-baseline",
		dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"),
		cmdline:  dataInitCmdline,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	requireGuestCommand(t, vm, `
set -eu
case ",$(findmnt -no OPTIONS /)," in *,ro,*) ;; *) exit 1;; esac
test "$(findmnt -no FSTYPE /etc)" = overlay

# Use a test-only image unit and a harmless metadata override, not an engine workload.
unit=sbxr-vm-ready.service
fragment=$(systemctl show --value -p FragmentPath "$unit")
test "$fragment" = /usr/lib/systemd/system/$unit
mkdir -p "/etc/systemd/system/$unit.d"
printf '[Unit]\nDescription=Stage 5 inventory check\n' >"/etc/systemd/system/$unit.d/inventory.conf"
systemctl daemon-reload
test "$(systemctl show --value -p Description "$unit")" = 'Stage 5 inventory check'
test "$(systemctl show --value -p Transient "$unit")" = no
test "$(systemctl show --value -p FragmentPath "$unit")" = "$fragment"
`)
}
