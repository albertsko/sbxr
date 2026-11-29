//go:build vm

package vmtest

import (
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// TestBuildHistoryAfterClientExit checks the embedded builder, not the client's exit code.
func TestBuildHistoryAfterClientExit(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name:     "build-history",
		dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"),
		cmdline:  dataInitCmdline,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	requireGuestCommand(t, vm, `
set -eu
work=$(mktemp -d)
cd "$work"
cp /usr/libexec/sbxr/vm-probe probe
printf 'FROM scratch\nCOPY probe /probe\nRUN ["/probe","listen","127.0.0.1:34000"]\n' >Dockerfile
setsid docker buildx build --progress=plain --network=none . </dev/null >build.log 2>&1 &
client=$!
ref=
for ((i=0; i<60; i++)); do
    ref=$(docker buildx history ls | awk '$3 == "Running" {print $1}')
    if [[ -n "$ref" ]] && grep -Fq 'RUN ["/probe"' build.log; then break; fi
    sleep 0.25
done
test -n "$ref"
grep -Fq 'RUN ["/probe"' build.log
kill -KILL -- "-$client"
wait "$client" || test "$?" -eq 137

# The process that owns the build connection is gone. Read the engine record by identity.
for ((i=0; i<120; i++)); do
    docker buildx history inspect "$ref" >history
    if grep -Eq '^Status:[[:space:]]+(Canceled|Error|Failed)$' history; then
        exit 0
    fi
    sleep 0.25
done
cat history >&2
exit 1
`)
}

func TestPrivateBuildAfterShellExit(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name: "private-build", dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"), cmdline: dataInitCmdline,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	requireGuestCommand(t, vm, `set -eu
cd "$(mktemp -d)"
cp /usr/libexec/sbxr/vm-probe probe
printf 'FROM scratch\nCOPY probe /probe\nRUN ["/probe","listen","127.0.0.1:34000"]\n' >Dockerfile
export DOCKER_HOST=unix:///run/sbxr/dockerd.sock
nohup setsid docker buildx build --network=none --progress=plain . </dev/null >build.log 2>&1 &
echo "$!" >/tmp/private-build-pid
for ((i=0; i<60; i++)); do
    ref=$(docker buildx history ls | awk '$3 == "Running" {print $1; exit}')
    if [[ -n "$ref" ]] && grep -Fq 'RUN ["/probe"' build.log; then
        echo "$ref" >/tmp/private-build-ref
        exit 0
    fi
    sleep .25
done
exit 1`)
	waitForActivity(t, vm, func(a guestapi.GuestActivity) bool { return a.Counts.Builds == 1 })
	requireGuestCommand(t, vm, `kill -KILL -- "-$(cat /tmp/private-build-pid)"`)

	// Each shell has closed before sampling. Check the same solve independently of client or peer state.
	deadline := time.Now().Add(30 * time.Second)

	for time.Now().Before(deadline) {
		a, err := vm.client.Activity(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		out := requireGuestCommand(t, vm, `set -eu
docker buildx history inspect "$(cat /tmp/private-build-ref)" >/tmp/private-build-history
awk '/^Status:/ {print "solve-state=" $2}' /tmp/private-build-history`)
		switch {
		case strings.Contains(out, "solve-state=Running"):
			if a.Counts.Builds == 0 {
				t.Fatalf("lost running private solve after client and shell exit: %+v", a)
			}
		case strings.Contains(out, "solve-state=Canceled"), strings.Contains(out, "solve-state=Error"), strings.Contains(out, "solve-state=Failed"):
			waitForActivity(t, vm, func(a guestapi.GuestActivity) bool {
				return a.Counts.Builds == 0 && (a.Complete || a.Reason == guestapi.ActivityIncomplete)
			})

			return
		default:
			t.Fatalf("unclassified private solve: %s", out)
		}
	}

	t.Fatal("private solve did not reach a terminal history state")
}
