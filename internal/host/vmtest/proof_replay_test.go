//go:build vm

package vmtest

import (
	"path/filepath"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

//nolint:paralleltest // One VM owns the virtualization resources.
func TestPinnedReplayCatchesTransientGapWork(
	t *testing.T,
) {
	dir := shortVMTempDir(t)
	host := filepath.Join(dir, guestapi.HostSocketName)
	startTrustVMHost(t, host)

	vm := startVM(t, loadEnvironment(t), vmOptions{
		name: "proof-replay", cmdline: dataInitCmdline, dataPath: createDataDisk(t, dir, "data.ext4"), hostSocket: host,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	// This is the workload under observation, not an object created by the observer as a subscription marker.
	requireGuestCommand(t, vm, `set -eu
export DOCKER_HOST=unix:///run/sbxr/dockerd.sock
work=$(mktemp -d)
tar -C /usr/libexec/sbxr -cf - vm-probe | docker import - proof-replay:local >/dev/null
id=$(docker create --network=none proof-replay:local /vm-probe payload)
t0=$(docker info --format '{{.SystemTime}}')
before=$(docker ps -q)
docker start -a "$id" >/dev/null
test "$before" = "$(docker ps -q)"
t1=$(docker info --format '{{.SystemTime}}')
docker events --since "$t0" --until "$t1" --format '{{.Actor.ID}} {{.Action}}' >"$work/timed"
grep -Fxq "$id start" "$work/timed"
grep -Fxq "$id die" "$work/timed"

# Exercise the pinned API directly, with no event filter or positive upper time bound.
printf 'GET /v1.52/events?since=-9223372037.145224192&until=0 HTTP/1.1\r\nHost: docker\r\nConnection: close\r\n\r\n' |
    timeout 4 docker system dial-stdio >"$work/ring"
grep -Fq '200 OK' "$work/ring"
grep -F '"Action":"start"' "$work/ring" | grep -Fq "$id"
grep -F '"Action":"die"' "$work/ring" | grep -Fq "$id"`)
}
