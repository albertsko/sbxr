//go:build vm

package vmtest

import (
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestInternalFrontendExecutorAfterClientExit(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	dir := shortVMTempDir(t)
	vm := startVM(t, loadEnvironment(t), vmOptions{
		name: "proof-executor", cmdline: dataInitCmdline, dataPath: createDataDisk(t, dir, "data.ext4"),
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	// Buildx v0.39.1 marks --call solves Internal. A local gateway frontend executes /run from its named context.
	// The shebang launches the offline probe and waits for cancellation, without pulling an image.
	requireGuestCommand(t, vm, `set -eu
export DOCKER_HOST=unix:///run/sbxr/dockerd.sock
work=$(mktemp -d)
cd "$work"
mkdir frontend build
cp /usr/libexec/sbxr/vm-probe frontend/executor-proof
printf '#!/executor-proof await-release\n' >frontend/run
chmod +x frontend/run
printf '# syntax=proof-frontend\nFROM scratch\n' >build/Dockerfile
tar -C frontend -cf - executor-proof | docker import - proof-witness:local >/dev/null
docker create --network=none proof-witness:local /executor-proof payload >/dev/null
nohup setsid docker buildx build --call=outline --network=none --progress=plain \
    --build-context proof-frontend=./frontend ./build </dev/null >/tmp/proof-build.log 2>&1 &
echo "$!" >/tmp/proof-build.pid
for ((i=0; i<120; i++)); do
    for p in /proc/[0-9]*; do
        if [[ "$p/exe" -ef "$p/root/executor-proof" ]]; then
            echo "$p" >/tmp/proof-executor.proc
            cat "$p/cgroup"
            running=$(docker buildx history ls --filter status=running --format '{{.Status}}')
            test -z "$running"
            exit
        fi
    done
    kill -0 "$(cat /tmp/proof-build.pid)" || break
    sleep .1
done
cat /tmp/proof-build.log >&2
exit 1`)

	waitForActivity(t, vm, func(a guestapi.GuestActivity) bool { return a.Counts.Builds > 0 })
	requireGuestCommand(t, vm, `kill -KILL -- "-$(cat /tmp/proof-build.pid)"`)

	// Read the PID after sampling so only an executor that survived the sample makes zero invalid.
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		a, err := vm.client.Activity(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		out := requireGuestCommand(t, vm, `p=$(cat /tmp/proof-executor.proc)
if [[ "$p/exe" -ef "$p/root/executor-proof" ]]; then echo executor-live; else echo executor-exited; fi`)
		if strings.Contains(out, "executor-live") && a.Complete && a.Counts.Builds == 0 {
			t.Fatalf("live internal executor lost after client exit: %+v", a)
		}

		if strings.Contains(out, "executor-exited") {
			waitForActivity(t, vm, func(a guestapi.GuestActivity) bool {
				return a.Complete && a.Counts.Builds == 0 && a.Counts.Connections == 0 && a.Counts.BuildKitSessions == 0
			})

			return
		}

		time.Sleep(100 * time.Millisecond)
	}

	t.Fatal("did not observe the executor exit after client cancellation")
}
