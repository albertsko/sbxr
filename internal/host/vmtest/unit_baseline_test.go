//go:build vm

package vmtest

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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
test "$(findmnt -no FSTYPE /run)" = tmpfs
test -x /run/sbxr/sbxr-guest
test ! -e /usr/libexec/sbxr/sbxr-guest
test "$(systemctl show -p FragmentPath --value sbxr-guest.service)" = /run/systemd/system/sbxr-guest.service
systemctl show -p DropInPaths --value docker.service | grep -F /run/systemd/system/docker.service.d/sbxr.conf
test "$(findmnt -no FSTYPE -T /var/lib/docker)" = ext4
test "$(findmnt -no FSTYPE -T /var/lib/containerd)" = ext4
test ! -e /sbxr/data/etc/upper/systemd/system/sbxr-guest.service
test ! -e /usr/lib/systemd/system/sbxr-guest.service
test "$(cat /etc/hostname)" = sbxr
test "$(cat /etc/resolv.conf)" = "$(printf 'nameserver 10.200.0.1\nnameserver fd00:5b58::1')"

# Use a test-only image unit and a harmless metadata override, not an engine workload.
unit=sbxr-vm-ready.service
fragment=$(systemctl show --value -p FragmentPath "$unit")
test "$fragment" = /usr/lib/systemd/system/$unit
mkdir -p "/etc/systemd/system/$unit.d"
printf '[Unit]\nDescription=Unit inventory check\n' >"/etc/systemd/system/$unit.d/inventory.conf"
systemctl daemon-reload
test "$(systemctl show --value -p Description "$unit")" = 'Unit inventory check'
test "$(systemctl show --value -p Transient "$unit")" = no
test "$(systemctl show --value -p FragmentPath "$unit")" = "$fragment"
`)
}

//nolint:paralleltest // One VM owns the virtualization resources.
func TestGuestBootRejectsUnsafeData(t *testing.T) {
	env := loadEnvironment(t)
	for _, tc := range []struct {
		name       string
		cmdline    string
		lastByte   byte
		diagnostic string
	}{
		{"no-permission", "", 0, "data disk formatting is not permitted"},
		{"nonblank-tail", dataInitCmdline, 1, "data disk is not blank"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := make([]byte, 4<<20)
			data[len(data)-1] = tc.lastByte

			path := filepath.Join(shortVMTempDir(t), "disposable.ext4")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}

			vm := startVM(t, env, vmOptions{name: tc.name, dataPath: path, cmdline: tc.cmdline})

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()

			waitForVMExit(ctx, t, vm)
			console := readConsole(t, vm)
			assertConsole(t, console, "guest init: ", tc.diagnostic)

			if strings.Contains(console, "SBXR_SYSTEMD_BOOT") || strings.Contains(console, "systemd[1]") {
				t.Fatal("unsafe disk reached systemd readiness")
			}

			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			if !bytes.Equal(after, data) {
				t.Fatal("rejected boot modified the data disk")
			}
		})
	}
}
