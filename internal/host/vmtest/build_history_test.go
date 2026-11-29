//go:build vm

package vmtest

import "testing"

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
