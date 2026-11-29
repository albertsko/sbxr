//go:build vm

package vmtest

import "testing"

// TestPrivateEnginePermissions verifies the DAC boundary, not exclusivity to the proxy.
func TestPrivateEnginePermissions(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name:     "engine-permissions",
		dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"),
		cmdline:  dataInitCmdline,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	requireGuestCommand(t, vm, `
set -eux
sock=/run/sbxr/dockerd.sock
test "$(stat -c '%u:%g:%a' "$sock")" = 0:0:600
if runuser -u nobody -- docker --host "unix://$sock" info >/tmp/engine-access 2>&1; then
    exit 1
fi
grep -Fiq 'permission denied' /tmp/engine-access || { cat /tmp/engine-access; exit 1; }
docker info >/dev/null
if docker create --pull=never --mount "type=bind,source=$sock,target=/private" \
    nonexistent:gate >/tmp/mount-result 2>&1; then
    exit 1
fi
grep -Fq 'bind source overlaps the private guest runtime' /tmp/mount-result || { cat /tmp/mount-result; exit 1; }
ln -s /run/sbxr /tmp/runtime-alias
if docker create --pull=never -v /tmp/runtime-alias/dockerd.sock:/private nonexistent:gate >/tmp/mount-result 2>&1; then
    exit 1
fi
grep -Fq 'bind source overlaps the private guest runtime' /tmp/mount-result || { cat /tmp/mount-result; exit 1; }
# The supported administrative shell is a separate process with owner access.
test "$(id -u)" = 0
test -w "$sock"
`)
}
