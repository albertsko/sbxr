//go:build vm

package guestproxytest

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// kaslrBoots is the number of fresh guest boots compared by TestKernelLayoutRandomization.
const kaslrBoots = 3

// kaslrProbe hashes the running kernel's virtual text base and physical code base with a
// per-run salt inside the guest. Only the salted digests leave the guest, so the test can
// compare layouts across boots without logging or storing a kernel address. The markers
// are split so the echoed script never matches them.
const kaslrProbe = `set -eu
salt=%s
# Without KALLSYMS_ALL, _text can be absent. _stext and the first text symbol move with it.
virt=$(awk '$3 == "_text" { t = $1 } $3 == "_stext" { s = $1 } f == "" && ($2 == "T" || $2 == "t") { f = $1 } END { print (t != "" ? t : (s != "" ? s : f)) }' /proc/kallsyms)
phys=$(awk -F ' : ' '/Kernel code/ { gsub(/ /, "", $1); print $1; exit }' /proc/iomem)
digest() { printf '%%s:%%s' "$salt" "$1" | sha256sum | cut -d ' ' -f 1; }
field() { case "$1" in "") echo missing ;; *[!0]*) echo readable ;; *) echo zero ;; esac; }
vstate=$(field "$virt")
pstate=$(field "$phys")
capeff=$(awk '/^CapEff:/ { print $2 }' /proc/self/status)
capsyslog=no
[ $(( (0x$capeff >> 34) & 1 )) -eq 1 ] && capsyslog=yes
state=readable
[ "$vstate" = readable ] && [ "$pstate" = readable ] || state="unreadable(virt=$vstate,phys=$pstate,kptr_restrict=$(cat /proc/sys/kernel/kptr_restrict),cap_syslog=$capsyslog)"
printf '%%s%%s\n' 'KASLR_' "STATE=$state"
if [ "$state" = readable ]; then
	printf '%%s%%s\n' 'KASLR_' "VIRT=$(digest "$virt")"
	printf '%%s%%s\n' 'KASLR_' "PHYS=$(digest "$phys")"
fi`

// TestKernelLayoutRandomization measures whether the guest kernel's virtual and physical
// base addresses change across fresh boots under the unchanged direct loader. Decision
// 0009 requires confirming effective KASLR rather than inferring it from RANDOMIZE_BASE=y.
// The test fails when a base cannot be read. It reports, and does not fail on, an absent
// randomization, so the result is recorded either way.
func TestKernelLayoutRandomization(t *testing.T) { //nolint:paralleltest // Owns real VMs.
	env := loadVMEnvironment(t)

	saltBytes := make([]byte, 32)
	if _, err := rand.Read(saltBytes); err != nil {
		t.Fatal(err)
	}

	salt := hex.EncodeToString(saltBytes)
	virt := map[string]struct{}{}
	phys := map[string]struct{}{}
	bootIDs := map[string]struct{}{}

	for boot := range kaslrBoots {
		work := shortVMDirectory(t)
		hostSocket := filepath.Join(work, guestapi.HostSocketName)
		api := newTestHostAPI(t, hostSocket)

		api.start(t.Context())

		vm := startProxyVM(t, env, work, hostSocket)
		info := waitForProxyGuest(t, vm)
		bootIDs[info.BootID] = struct{}{}

		output := runGuestShell(t, vm.agent, fmt.Sprintf(kaslrProbe, salt))
		if state := kaslrMarker(t, output, "KASLR_STATE="); state != "readable" {
			t.Fatalf("boot %d: kernel bases are %s for root; do not lower kptr_restrict to read them", boot+1, state)
		}

		virt[kaslrMarker(t, output, "KASLR_VIRT=")] = struct{}{}
		phys[kaslrMarker(t, output, "KASLR_PHYS=")] = struct{}{}

		shutdownProxyVM(t, vm)
		api.stop()
	}

	if len(bootIDs) != kaslrBoots {
		t.Fatalf("got %d distinct boot IDs, want %d fresh boots", len(bootIDs), kaslrBoots)
	}

	result := fmt.Sprintf("KASLR boots=%d virtual_base_varies=%t virtual_distinct=%d physical_base_varies=%t physical_distinct=%d",
		kaslrBoots, len(virt) > 1, len(virt), len(phys) > 1, len(phys))
	t.Log(result)

	if dir := os.Getenv("SBXR_VM_ARTIFACT_DIR"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "kernel-kaslr.txt"), []byte(result+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func kaslrMarker(t *testing.T, output, marker string) string {
	t.Helper()

	value := strings.TrimSpace(markerValue(t, output, marker))
	if value == "" {
		t.Fatalf("guest shell output has an empty %q", marker)
	}

	return value
}
