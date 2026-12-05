//go:build vm

package vmtest

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

//nolint:paralleltest // One VM owns the virtualization resources.
func TestConditionalShutdownFailsClosed(
	t *testing.T,
) {
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name: "idle-fence", dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"), cmdline: dataInitCmdline,
	})

	info := waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	token := guestclient.NewControlToken()
	if err := vm.client.BindControl(t.Context(), info.BootID, token); err != nil {
		t.Fatal(err)
	}

	requireGuestCommand(
		t,
		vm,
		`nohup setsid docker events </dev/null >/dev/null 2>&1 & echo "$!" >/tmp/fence-events-pid`,
	)
	a := waitForActivity(t, vm, func(a guestapi.GuestActivity) bool { return a.Counts.Connections > 0 })

	id := fenceIdentity(a)
	_, err := vm.client.PrepareIdleStop(t.Context(), id, guestclient.NewControlToken())
	requireFenceRejection(t, err, "forbidden")
	fence, err := vm.client.PrepareIdleStop(t.Context(), id, token)
	requireFenceRejection(t, err, "idle_unavailable")

	if fence.Fence != "" {
		t.Fatal("busy guest issued a fence")
	}

	fence = guestapi.IdleStopResponse{IdleIdentity: id, Fence: strings.Repeat("a", 64)}
	requireFenceRejection(t, vm.client.CommitIdleStop(t.Context(), fence, guestclient.NewControlToken()), "forbidden")
	requireFenceRejection(t, vm.client.AbortIdleStop(t.Context(), fence, guestclient.NewControlToken()), "forbidden")
	requireFenceRejection(t, vm.client.CommitIdleStop(t.Context(), fence, token), "idle_unavailable")
	requireFenceRejection(t, vm.client.AbortIdleStop(t.Context(), fence, token), "idle_unavailable")
	fence.BootID = "other-boot"
	requireFenceRejection(t, vm.client.CommitIdleStop(t.Context(), fence, token), "forbidden")
	requireGuestCommand(t, vm, `kill "$(cat /tmp/fence-events-pid)"`)
	t.Log(requireGuestCommand(t, vm, `docker version --format '{{.Server.Version}}'`))
}

//nolint:paralleltest // One VM owns the virtualization resources.
func TestConditionalShutdownFromCompleteIdle(
	t *testing.T,
) {
	dir := shortVMTempDir(t)
	host := filepath.Join(dir, guestapi.HostSocketName)
	docker := filepath.Join(dir, guestapi.DockerSocketName)

	startTrustVMHost(t, host)

	vm := startVM(t, loadEnvironment(t), vmOptions{
		name: "idle-commit", cmdline: dataInitCmdline, dataPath: createDataDisk(t, dir, "data.ext4"),
		hostSocket: host, dockerSocket: docker,
	})
	info := waitForGuest(t, vm)

	token := guestclient.NewControlToken()
	if err := vm.client.BindControl(t.Context(), info.BootID, token); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", docker)
		},
	}}
	defer client.CloseIdleConnections()

	// A bounded event stream is a real request even if it closes between snapshots.
	// A metadata probe such as GET /version must not invalidate the fence.
	publicArrival := func() {
		restartRequest(t, client, http.MethodGet, "/v1.52/events?since=1&until=2", http.StatusOK, nil)
	}
	prepare := func() (guestapi.IdleStopResponse, time.Time) {
		t.Helper()

		var quiet guestapi.IdleIdentity

		var since time.Time

		a := waitForActivity(t, vm, func(a guestapi.GuestActivity) bool {
			if a.BootID != info.BootID || !a.Complete || a.Counts != (guestapi.GuestCounts{}) {
				quiet = guestapi.IdleIdentity{}
				return false
			}

			if id := fenceIdentity(a); id != quiet {
				quiet, since = id, time.Now()
				return false
			}

			return time.Since(since) >= time.Second
		})
		start := time.Now()

		fence, err := vm.client.PrepareIdleStop(t.Context(), fenceIdentity(a), token)
		if err != nil {
			t.Fatalf("prepare from complete idle observation %+v: %v", a, err)
		}

		return fence, start
	}

	const lifetime = 3 * time.Second

	expired, _ := prepare()

	time.Sleep(lifetime + 100*time.Millisecond)

	a, err := vm.client.Activity(t.Context())
	if err != nil || !a.Complete || a.Counts != (guestapi.GuestCounts{}) || fenceIdentity(a) != expired.IdleIdentity {
		t.Fatalf(
			"lost quiet identity during expiry test: fence %+v, activity %+v, err %v",
			expired.IdleIdentity,
			a,
			err,
		)
	}

	requireFenceRejection(t, vm.client.CommitIdleStop(t.Context(), expired, token), "idle_unavailable")
	publicArrival()

	for _, arrival := range []struct {
		name string
		run  func()
	}{
		{"shell", func() { requireGuestCommand(t, vm, "true") }},
		{"public Docker", publicArrival},
	} {
		fence, start := prepare()

		arrival.run()
		requireFenceRejection(t, vm.client.CommitIdleStop(t.Context(), fence, token), "idle_unavailable")

		if time.Since(start) >= lifetime {
			t.Fatalf("%s arrival: cannot distinguish invalidation from expiry", arrival.name)
		}
	}

	fence, _ := prepare()
	if err := vm.client.CommitIdleStop(t.Context(), fence, token); err != nil {
		t.Fatalf("commit fresh fence: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	waitForVMExit(ctx, t, vm) // Only conditional commit may terminate this VM. Do not request administrative shutdown.
}

func fenceIdentity(a guestapi.GuestActivity) guestapi.IdleIdentity {
	return guestapi.IdleIdentity{
		Version:       a.Version,
		BootID:        a.BootID,
		ObserverEpoch: a.ObserverEpoch,
		Sequence:      a.Sequence,
	}
}

func requireFenceRejection(t *testing.T, err error, code string) {
	t.Helper()

	remote, ok := errors.AsType[*guestclient.RemoteError](err)
	if !ok || remote.Code != code {
		t.Fatalf("got %v, want guest rejection %s", err, code)
	}
}
