//go:build vm

package vmtest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestGuestServiceInventory records installed service identities, including inactive units.
func TestGuestServiceInventory(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name:     "unit-inventory",
		dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"),
		cmdline:  dataInitCmdline,
	})

	waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	output := requireGuestCommand(t, vm, `
set -eu
systemctl list-unit-files --no-legend --no-pager --type=service | awk '{print $1}' | sort -u > /tmp/service-files
while read -r unit; do
    instance=${unit/@.service/@inventory.service}
    identity=$(systemctl show -p LoadState,User,Group,SupplementaryGroups,DynamicUser "$instance") || exit 1
    printf '\nSBXR_SERVICE %s %s\n' "$unit" "$(echo "$identity" | tr '\n' ' ')"
done < /tmp/service-files
`)

	var services []string

	for line := range strings.Lines(output) {
		if name, found := strings.CutPrefix(line, "SBXR_SERVICE "); found {
			services = append(services, strings.TrimSpace(name))
		}
	}

	if len(services) == 0 {
		t.Fatal("no service definitions reported")
	}

	slices.Sort(services)

	path := filepath.Join(env.artifactDir, "service-identities.txt")
	if err := os.WriteFile(path, []byte(strings.Join(services, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
