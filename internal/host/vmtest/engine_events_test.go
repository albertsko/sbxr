//go:build vm

package vmtest

import (
	"path/filepath"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestEngineEventLifetimes(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	dir := shortVMTempDir(t)
	host := filepath.Join(dir, guestapi.HostSocketName)
	startTrustVMHost(t, host)

	vm := startVM(t, env, vmOptions{
		name:       "engine-events",
		dataPath:   createDataDisk(t, dir, "data.ext4"),
		cmdline:    dataInitCmdline,
		hostSocket: host,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	requireGuestCommand(t, vm, `
set -eu
work=$(mktemp -d)
cd "$work"
cp /usr/libexec/sbxr/vm-probe probe
printf 'FROM scratch\nCOPY probe /probe\nENTRYPOINT ["/probe"]\n' >Dockerfile
docker build --network=none -t events:gate . >/dev/null
docker events --since 2s --format '{{.Actor.ID}} {{.Action}} {{index .Actor.Attributes "execID"}}' >events &
observer=$!
trap 'kill "$observer" 2>/dev/null || true' EXIT

# A visible create event establishes that the subscription preceded the inventories.
container=$(docker create --network=none events:gate listen 127.0.0.1:34000)
for ((i=0; i<100; i++)); do
    grep -q "^$container create " events && break
    sleep 0.05
done
grep -q "^$container create " events
docker start "$container" >/dev/null
docker exec -d "$container" /probe await-release
for ((i=0; i<100; i++)); do
    exec_id=$(awk '/ exec_start: \/probe await-release / {print $NF}' events)
    [[ -z "$exec_id" ]] || break
    sleep 0.05
done
test -n "$exec_id"
docker inspect --format '{{json .ExecIDs}}' "$container" | grep -Fq "$exec_id"
if grep -Fq "exec_die $exec_id" events; then exit 1; fi
for ((i=0; i<100; i++)); do
    if docker exec "$container" /probe release; then break; fi
    sleep 0.05
done
for ((i=0; i<100; i++)); do
    grep -Fq "exec_die $exec_id" events && break
    sleep 0.05
done
grep -Fq "exec_die $exec_id" events

before=$(docker ps -q)
short=$(docker create --network=none events:gate payload)
docker start -a "$short"
docker wait "$short" >/dev/null
after=$(docker ps -q)
test "$before" = "$after"
for ((i=0; i<100; i++)); do
    grep -q "^$short die " events && break
    sleep 0.05
done
grep -q "^$short start " events
grep -q "^$short die " events
`)
}
