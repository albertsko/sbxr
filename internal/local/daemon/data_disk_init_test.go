package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestGuestKernelCmdlineFormatPermission(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		allow bool
		want  string
	}{
		{allow: false, want: ""},
		{allow: true, want: "sbxr.data_init=blank"},
	} {
		got, err := guestKernelCmdline(nil, tc.allow)
		if err != nil || got != tc.want {
			t.Fatalf("guestKernelCmdline(nil, %v) = %q, %v, want %q", tc.allow, got, err, tc.want)
		}
	}

	got, err := guestKernelCmdline([]string{"https://mirror.example"}, false)
	if err != nil || strings.Contains(got, "sbxr.data_init") ||
		!strings.HasPrefix(got, guestapi.RegistryMirrorsKernelArgument+"=") {
		t.Fatalf("mirrors without permission = %q, %v", got, err)
	}
}

func TestDataFormatAllowed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	disk := filepath.Join(dir, "data.img")
	if err := os.WriteFile(disk, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	identity, err := state.DataDiskIdentityOf(disk)
	if err != nil {
		t.Fatal(err)
	}

	if !dataFormatAllowed(&identity, disk) {
		t.Fatal("matching marker refused")
	}

	if dataFormatAllowed(nil, disk) {
		t.Fatal("missing marker allowed formatting")
	}

	if dataFormatAllowed(&identity, filepath.Join(dir, "missing")) {
		t.Fatal("missing disk allowed formatting")
	}

	replacement := disk + ".new"
	if err := os.WriteFile(replacement, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(replacement, disk); err != nil {
		t.Fatal(err)
	}

	if dataFormatAllowed(&identity, disk) {
		t.Fatal("replaced disk inherited format permission")
	}
}

func TestMarkGuestReadyClearsFormatPermission(t *testing.T) {
	t.Parallel()
	actor := newReadinessHost(t)
	actor.vm.DataDiskInit = &state.DataDiskIdentity{Device: 1, Inode: 2}
	actor.vm.Intent = state.IntentWake

	actor.markGuestReadyLocked("boot-1")

	if actor.vm.DataDiskInit != nil || actor.vm.GuestBootID != "boot-1" || actor.vm.Intent != "" {
		t.Fatalf("vm after ready = %+v", actor.vm)
	}
}
