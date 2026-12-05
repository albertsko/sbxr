//go:build vm

package vmtest

import (
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
)

//nolint:paralleltest // One VM owns the virtualization resources.
func TestGuestShellScopeAfterDisconnect(
	t *testing.T,
) {
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name:     "shell-scope",
		dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"),
		cmdline:  dataInitCmdline,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	requireGuestCommand(t, vm, `
set -eu
scope=$(cut -d: -f3 /proc/self/cgroup)
case "$scope" in /sbxrshell.slice/sbxr-shell-*.scope) ;; *) echo "unexpected scope $scope"; exit 1;; esac
printf '%s\n' "$scope" >/tmp/first-scope
nohup setsid sleep 120 </dev/null >/dev/null 2>&1 &
echo "$!" >/tmp/child-pid
`)

	if count, err := vm.client.ShellScopes(t.Context()); err != nil || count == 0 {
		t.Fatalf("detached child's shell scopes = %d, err = %v", count, err)
	}

	// requireGuestCommand closed the first PTY. Inspect from a different session.
	requireGuestCommand(t, vm, `
set -eu
scope=$(cat /tmp/first-scope)
test "$(cut -d: -f3 /proc/self/cgroup)" != "$scope"
pid=$(cat /tmp/child-pid)
test "$(cut -d: -f3 "/proc/$pid/cgroup")" = "$scope"
events=/sys/fs/cgroup$scope/cgroup.events
grep -qx 'populated 1' "$events"
kill "$pid"
for ((i=0; i<100; i++)); do
    [[ -e "$events" ]] || exit 0
    grep -qx 'populated 0' "$events" && exit 0
    sleep 0.05
done
cat "$events"
exit 1
`)

	waitForEmptyShellScopes(t, vm.client)

	// A manager-owned unit is not a forked descendant of the originating PTY.
	requireGuestCommand(t, vm, `systemd-run --quiet --unit=sbxr-gate-work /bin/sleep 90`)
	waitForEmptyShellScopes(t, vm.client)

	requireGuestCommand(
		t,
		vm,
		`systemctl is-active --quiet sbxr-gate-work.service && systemctl stop sbxr-gate-work.service`,
	)
}

func waitForEmptyShellScopes(t *testing.T, client *guestclient.Client) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		count, err := client.ShellScopes(t.Context())
		if err == nil && count == 0 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("remaining shell scopes = %d, err = %v", count, err)
		}

		time.Sleep(25 * time.Millisecond)
	}
}
