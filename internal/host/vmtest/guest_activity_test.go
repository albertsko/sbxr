//go:build vm

package vmtest

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestProxyActivityIPC(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	dir := shortVMTempDir(t)
	host := filepath.Join(dir, guestapi.HostSocketName)
	startTrustVMHost(t, host)

	vm := startVM(t, env, vmOptions{
		name: "activity-ipc", dataPath: createDataDisk(t, dir, "data.ext4"), cmdline: dataInitCmdline, hostSocket: host,
	})

	info := waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	// Docker can answer before the unit observer has established its initial epoch.
	initial := waitForActivity(t, vm, func(a guestapi.GuestActivity) bool {
		return a.Complete && a.Counts.Connections == 0
	})
	if initial.BootID != info.BootID {
		t.Fatalf("unexpected guest identity: %+v", initial)
	}

	requireGuestCommand(t, vm, `nohup setsid docker events </dev/null >/dev/null 2>&1 & echo "$!" >/tmp/public-client`)
	busy := waitForActivity(t, vm, func(a guestapi.GuestActivity) bool { return a.Counts.Connections > 0 })
	requireGuestCommand(t, vm, `kill "$(cat /tmp/public-client)"`)
	ended := waitForActivity(t, vm, func(a guestapi.GuestActivity) bool { return a.Counts.Connections == 0 })

	if initial.ObserverEpoch != busy.ObserverEpoch || busy.ObserverEpoch != ended.ObserverEpoch ||
		initial.Sequence >= busy.Sequence || busy.Sequence >= ended.Sequence {
		t.Fatalf("unexpected observation sequence: %+v, %+v, %+v", initial, busy, ended)
	}

	// A populated cgroup with no owning unit prevents an inventory but does not interrupt D-Bus coverage.
	requireGuestCommand(t, vm, `set -eu
group=/sys/fs/cgroup/system.slice/sbxr-unowned
mkdir "$group"
nohup setsid sleep infinity </dev/null >/dev/null 2>&1 &
echo "$!" >/tmp/unowned-pid
echo "$!" >"$group/cgroup.procs"
grep -qx 'populated 1' "$group/cgroup.events"`)
	unknown := waitForUnownedCgroup(t, vm)
	requireGuestCommand(t, vm, `kill "$(cat /tmp/unowned-pid)"`)
	recovered := waitForActivity(t, vm, func(a guestapi.GuestActivity) bool { return a.Complete })

	if unknown.ObserverEpoch != ended.ObserverEpoch || recovered.ObserverEpoch != unknown.ObserverEpoch ||
		unknown.Sequence <= ended.Sequence || recovered.Sequence <= unknown.Sequence {
		t.Fatalf("inventory failure interrupted event coverage: %+v, %+v, %+v", ended, unknown, recovered)
	}

	requireGuestCommand(t, vm, `set -eu
work=$(mktemp -d)
cd "$work"
cp /usr/libexec/sbxr/vm-probe probe
printf 'FROM scratch\nCOPY probe /probe\nENTRYPOINT ["/probe"]\n' >Dockerfile
docker build --network=none -t activity:gate . >/dev/null
docker run -d --name gate-main --network=none activity:gate listen 127.0.0.1:34000
docker exec -d gate-main /probe await-release`)
	waitForActivity(
		t,
		vm,
		func(a guestapi.GuestActivity) bool { return a.Counts.Containers == 1 && a.Counts.Exec == 1 },
	)
	requireGuestCommand(t, vm, `docker exec gate-main /probe release`)
	waitForActivity(
		t,
		vm,
		func(a guestapi.GuestActivity) bool { return a.Counts.Containers == 1 && a.Counts.Exec == 0 },
	)

	requireGuestCommand(t, vm, `set -eu
work=$(mktemp -d)
cd "$work"
cp /usr/libexec/sbxr/vm-probe probe
printf 'FROM scratch\nCOPY probe /probe\nRUN ["/probe","listen","127.0.0.1:34100"]\n' >Dockerfile
nohup setsid docker buildx build --network=none . </dev/null >/tmp/solve-log 2>&1 &
echo "$!" >/tmp/solve-pid`)
	waitForActivity(t, vm, func(a guestapi.GuestActivity) bool { return a.Counts.Builds == 1 })
	requireGuestCommand(t, vm, `kill -KILL -- "-$(cat /tmp/solve-pid)"`)
	waitForActivity(t, vm, func(a guestapi.GuestActivity) bool {
		return a.Counts.Builds == 0 && a.Counts.Containers == 1 && a.Complete
	})

	requireGuestCommand(t, vm, `systemctl stop sbxr-docker-proxy.service`)

	if a, err := vm.client.Activity(t.Context()); err == nil && a.Complete {
		t.Fatalf("observer loss returned complete evidence: %+v", a)
	}

	requireGuestCommand(t, vm, `systemctl start sbxr-docker-proxy.service`)
	waitForActivity(t, vm, func(a guestapi.GuestActivity) bool {
		return a.BootID == initial.BootID && a.ObserverEpoch != ended.ObserverEpoch && a.Counts.Containers == 1
	})
}

// Keep the cgroup populated past one full reading lifetime.
// Otherwise the test could see the setup shell's unit-change signal and remove the cgroup before reconciliation.
func waitForUnownedCgroup(t *testing.T, vm *runningVM) guestapi.GuestActivity {
	t.Helper()

	const freshness = 3 * time.Second // Poll each second; evidence expires after three seconds.

	ctx, cancel := context.WithTimeout(t.Context(), 2*freshness)
	defer cancel()

	select {
	case <-time.After(freshness):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	for {
		a, err := vm.client.Activity(ctx)
		if err == nil {
			if a.Complete {
				t.Fatalf("complete evidence with a populated unowned cgroup: %+v", a)
			}

			if a.Reason == "unit_observer_unavailable" {
				return a
			}
		}

		select {
		case <-ctx.Done():
			t.Fatalf("unowned cgroup never reported: %+v, activity error: %v, deadline: %v", a, err, ctx.Err())
		case <-tick.C:
		}
	}
}

func waitForActivity(t *testing.T, vm *runningVM, accept func(guestapi.GuestActivity) bool) guestapi.GuestActivity {
	t.Helper()

	until := time.Now().Add(8 * time.Second)

	for {
		result, err := vm.client.Activity(t.Context())
		if err == nil && accept(result) {
			return result
		}

		if time.Now().After(until) {
			t.Fatalf(
				"activity never matched: %+v, %v; build history diagnostics: %s",
				result,
				err,
				requireGuestCommand(
					t,
					vm,
					`docker buildx history ls --format '{{.Status}}'; cat /tmp/solve-log 2>/dev/null || true`,
				),
			)
		}

		time.Sleep(50 * time.Millisecond)
	}
}
