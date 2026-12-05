//go:build vm

package vmtest

import (
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

//nolint:paralleltest // One VM owns the virtualization resources.
func TestInternalFrontendExecutorAfterClientExit(
	t *testing.T,
) {
	dir := shortVMTempDir(t)
	vm := startVM(t, loadEnvironment(t), vmOptions{
		name: "proof-executor", cmdline: dataInitCmdline, dataPath: createDataDisk(t, dir, "data.ext4"),
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	// Buildx v0.39.1 marks --call solves Internal.
	// The gateway validates image capability labels before executing the entrypoint.
	requireGuestCommand(t, vm, `set -eu
export DOCKER_HOST=unix:///run/sbxr/dockerd.sock
work=$(mktemp -d)
cd "$work"
mkdir -p frontend build layout/blobs/sha256
cp /usr/libexec/sbxr/vm-probe frontend/executor-proof
case "$(uname -m)" in
    aarch64|arm64) arch=arm64 ;;
    x86_64|amd64) arch=amd64 ;;
    *) echo "unsupported guest architecture: $(uname -m)" >&2; exit 1 ;;
esac
blob() {
    local digest
    digest=$(sha256sum "$1")
    digest=${digest%% *}
    cp "$1" "layout/blobs/sha256/$digest"
    printf 'sha256:%s' "$digest"
}
descriptor() {
    printf '{"mediaType":"%s","digest":"%s","size":%d}' "$1" "$2" "$(wc -c <"$3")"
}
# An uncompressed OCI layer has the same digest in the manifest and config rootfs.diff_ids.
tar -C frontend -cf layer.tar executor-proof
layer=$(blob layer.tar)
cat >config.json <<EOF
{"architecture":"$arch","os":"linux","rootfs":{"type":"layers","diff_ids":["$layer"]},
"config":{"Entrypoint":["/executor-proof","await-release"],"Labels":{
"moby.buildkit.frontend.network.none":"true",
"moby.buildkit.frontend.caps":"moby.buildkit.frontend.contexts,`+
		`moby.buildkit.frontend.subrequests,moby.buildkit.frontend.inputs"}}}
EOF
config=$(blob config.json)
printf '{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":%s,"layers":[%s]}' \
    "$(descriptor application/vnd.oci.image.config.v1+json "$config" config.json)" \
    "$(descriptor application/vnd.oci.image.layer.v1.tar "$layer" layer.tar)" >manifest.json
manifest=$(blob manifest.json)
printf '{"imageLayoutVersion":"1.0.0"}' >layout/oci-layout
printf '{"schemaVersion":2,"manifests":[%s]}' \
    "$(descriptor application/vnd.oci.image.manifest.v1+json "$manifest" manifest.json)" >layout/index.json
printf '# syntax=proof-frontend\nFROM scratch\n' >build/Dockerfile
docker import layer.tar proof-witness:local >/dev/null
docker create --network=none proof-witness:local /executor-proof payload >/dev/null
nohup setsid docker buildx build --call=outline --network=none --progress=plain \
    --build-context "proof-frontend=oci-layout://$work/layout@$manifest" ./build </dev/null >/tmp/proof-build.log 2>&1 &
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
