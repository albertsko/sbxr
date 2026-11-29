//go:build vm

package vmtest

import (
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// TestSettledGuestAccounting checks that an otherwise idle VM has a stable zero vector.
func TestSettledGuestAccounting(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name: "quiet-activity", dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"), cmdline: dataInitCmdline,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	var (
		previous, latest guestapi.GuestActivity
		err              error
	)
	for range 15 {
		latest, err = vm.client.Activity(t.Context())
		if err == nil && latest.Counts == (guestapi.GuestCounts{}) && latest.Reason == guestapi.ActivityIncomplete &&
			latest.Sequence == previous.Sequence && latest.ObserverEpoch == previous.ObserverEpoch {
			return
		}

		previous = latest

		time.Sleep(time.Second)
	}

	units, unitErr := vm.client.UnitActivity(t.Context())
	transients := requireGuestCommand(t, vm, `journalctl -b -u sbxr-guest.service --no-pager -o cat | grep 'A2 unit classification' | tail -15`)
	t.Fatalf("idle observation did not settle: %+v, %v; units %+v, %v; per-unit reasons: %s", latest, err, units, unitErr, transients)
}
