package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const dataInitBootID = "data-init-boot"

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

func TestGuestReadyStateClearsFormatPermission(t *testing.T) {
	t.Parallel()
	actor := newReadinessHost(t)
	actor.vm.DataDiskInit = &state.DataDiskIdentity{Device: 1, Inode: 2}
	actor.vm.Intent = state.IntentWake

	actor.vm = guestReadyState(actor.vm, dataInitBootID)

	if actor.vm.DataDiskInit != nil || actor.vm.GuestBootID != dataInitBootID || actor.vm.Intent != "" {
		t.Fatalf("vm after ready = %+v", actor.vm)
	}
}

func TestDataFormatPermissionReadinessPersistence(t *testing.T) {
	t.Parallel()

	actor := newDataInitHost(t)
	assertDataFormatCmdline(t, actor, true)
	before := actor.vm
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := actor.persistGuestReadyLocked(ctx, dataInitBootID); !errors.Is(err, context.Canceled) {
		t.Fatalf("failed readiness write = %v, want context.Canceled", err)
	}

	if actor.vm.DataDiskInit != before.DataDiskInit || actor.vm.GuestBootID != before.GuestBootID ||
		actor.vm.Intent != before.Intent {
		t.Fatalf("failed readiness changed live state: %+v", actor.vm)
	}

	assertDataFormatCmdline(t, actor, true)

	if err := actor.persistGuestReadyLocked(t.Context(), dataInitBootID); err != nil {
		t.Fatal(err)
	}

	if actor.vm.DataDiskInit != nil || actor.vm.GuestBootID != dataInitBootID || actor.vm.Intent != "" {
		t.Fatalf("live ready state = %+v", actor.vm)
	}

	saved, err := actor.daemon.vms.Load(t.Context(), actor.name)
	if err != nil {
		t.Fatal(err)
	}

	if saved.DataDiskInit != nil || saved.GuestBootID != dataInitBootID || saved.Intent != "" {
		t.Fatalf("saved ready state = %+v", saved)
	}

	actor.vm = saved
	assertDataFormatCmdline(t, actor, false)
}

func TestDataFormatPermissionMissingDiskConfig(t *testing.T) {
	t.Parallel()

	actor := newDataInitHost(t)
	if err := os.Remove(actor.paths.DataDisk); err != nil {
		t.Fatal(err)
	}

	assertDataFormatCmdline(t, actor, false)
}

func newDataInitHost(t *testing.T) *host {
	t.Helper()

	actor := newReadinessHost(t)
	actor.daemon = newUnservedTestDaemon(t)
	actor.name = testHostName

	identity, err := actor.daemon.vms.CreateDataDisk(t.Context(), actor.name, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	actor.paths, err = actor.daemon.vms.Paths(actor.name)
	if err != nil {
		t.Fatal(err)
	}

	actor.vm.DataDiskInit = &identity
	actor.vm.Intent = state.IntentWake
	actor.effective.Memory.Value = "1GiB"

	return actor
}

func assertDataFormatCmdline(t *testing.T, actor *host, want bool) {
	t.Helper()

	cfg, err := actor.vmmConfig(actor.daemon.image)
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.Contains(cfg.Cmdline, "sbxr.data_init=blank"); got != want {
		t.Fatalf("cmdline = %q, want format permission %v", cfg.Cmdline, want)
	}
}
