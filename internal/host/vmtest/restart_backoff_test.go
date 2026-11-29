//go:build vm

package vmtest

import (
	"context"
	"encoding/json/v2"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestGuestRestartBackoff(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	dir := shortVMTempDir(t)
	host := filepath.Join(dir, guestapi.HostSocketName)
	docker := filepath.Join(dir, guestapi.DockerSocketName)

	startTrustVMHost(t, host)

	vm := startVM(t, env, vmOptions{
		name: "restart-backoff", cmdline: dataInitCmdline, dataPath: createDataDisk(t, dir, "data.ext4"),
		hostSocket: host, dockerSocket: docker,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	// Finish shell and image setup before starting the retry clock.
	requireGuestCommand(t, vm, `set -eu
cd "$(mktemp -d)"
cp /usr/libexec/sbxr/vm-probe probe
printf 'FROM scratch\nCOPY probe /probe\nENTRYPOINT ["/probe"]\n' >Dockerfile
docker build --network=none -t restart:gate . >/dev/null
docker create --name crash --network=none --restart on-failure:3 restart:gate connect 127.0.0.1:1`)

	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", docker)
		},
	}}
	defer client.CloseIdleConnections()

	readState := func() restartInspection {
		var state restartInspection
		restartRequest(t, client, http.MethodGet, "/containers/crash/json", http.StatusOK, &state)

		return state
	}
	if state := readState(); state.State.Status != "created" {
		t.Fatalf("expected a newly created container, got %+v", state)
	}

	waitForActivity(t, vm, func(a guestapi.GuestActivity) bool {
		return a.Reason == guestapi.ActivityIncomplete && a.Counts.Containers == 0
	})
	restartRequest(t, client, http.MethodPost, "/containers/crash/start", http.StatusNoContent, nil)

	busy := false
	deadline := time.Now().Add(15 * time.Second)

	for time.Now().Before(deadline) {
		before := readState()
		backoff := before.State.Status == "restarting" && before.State.Restarting
		exhausted := before.State.Status == "exited" && !before.State.Restarting && before.State.ExitCode == 1 && before.RestartCount == 3

		if (backoff && !busy) || exhausted {
			obs, err := vm.client.Activity(t.Context())
			after := readState()
			t.Logf("retry window: before=%+v after=%+v observation=%+v err=%v", before, after, obs, err)
			// Matching retry numbers exclude an unobserved transition through running and back into backoff.
			if before == after && err == nil && (obs.Reason == guestapi.ActivityIncomplete || backoff && obs.Counts.Containers == 1) {
				if backoff {
					if obs.Counts.Containers != 1 {
						t.Fatalf("stable backoff %+v reported %+v", before, obs)
					}

					busy = true
				} else {
					if !busy || obs.Counts.Containers != 0 {
						t.Fatalf("exhausted retries %+v reported %+v (observed busy backoff: %t)", before, obs, busy)
					}

					return
				}
			}
		}

		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("no stable exhausted observation: %+v (observed busy backoff: %t)", readState(), busy)
}

type restartInspection struct {
	RestartCount int `json:"RestartCount"`
	State        struct {
		Status     string `json:"Status"`
		Restarting bool   `json:"Restarting"`
		ExitCode   int    `json:"ExitCode"`
	} `json:"State"`
}

func restartRequest(t *testing.T, client *http.Client, method, path string, status int, result *restartInspection) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, "http://docker"+path, nil)
	if err != nil {
		t.Fatal(err)
	}

	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != status {
		t.Fatalf("%s %s returned %s", method, path, res.Status)
	}

	if result != nil {
		if err := json.UnmarshalRead(res.Body, result); err != nil {
			t.Fatal(err)
		}
	}
}
