package state

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestVMsWriteLoadAndRemove(t *testing.T) {
	t.Parallel()

	repository := NewVMs(t.TempDir())

	identity, err := CaptureProcess(os.Getpid(), ProcessVM, 3)
	if err != nil {
		t.Fatal(err)
	}

	want := VM{
		AgentProtocol:         7,
		HostID:                "019adf54-fbf2-73ea-921d-f8f853e2905c",
		CAProvisionPending:    true,
		CAProvisionStore:      "keychain",
		Generation:            3,
		CAPublishedGeneration: 2,
		DesiredRunning:        true,
		GuestBootID:           "guest-boot",
		Processes:             []ProcessIdentity{identity},
		Intent:                IntentWake,
		TransitionID:          5,
		ControlToken:          [32]byte{1, 2, 3},
	}

	if err := repository.Write(t.Context(), "dev-1", want); err != nil {
		t.Fatal(err)
	}

	got, err := repository.Load(t.Context(), "dev-1")
	if err != nil {
		t.Fatal(err)
	}

	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}

	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}

	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("Load() = %s, want %s", gotJSON, wantJSON)
	}

	want.DesiredRunning = false
	want.Intent = IntentIdleStop
	want.TransitionID++

	if err := repository.Write(t.Context(), "dev-1", want); err != nil {
		t.Fatal(err)
	}

	got, err = repository.Load(t.Context(), "dev-1")
	if err != nil {
		t.Fatal(err)
	}

	if got.Intent != IntentIdleStop || got.TransitionID != want.TransitionID || got.DesiredRunning ||
		got.GuestBootID != want.GuestBootID || got.ControlToken != want.ControlToken ||
		len(got.Processes) != 1 || got.Processes[0] != identity {
		t.Fatal("idle stop intent lost its target or outgoing boot identity")
	}

	paths, err := repository.Paths("dev-1")
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{paths.Dir, paths.CADirectory} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}

		if info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %04o, want 0700", path, info.Mode().Perm())
		}
	}

	info, err := os.Stat(paths.State)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Fatalf("%s mode = %04o, want 0600", paths.State, info.Mode().Perm())
	}

	if err := repository.Remove(t.Context(), "dev-1"); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(paths.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed state still exists: %v", err)
	}
}

func TestCreateDataDiskIsSparseAndExclusive(t *testing.T) {
	t.Parallel()

	const capBytes = int64(8 << 30)

	repository := NewVMs(t.TempDir())

	identity, err := repository.CreateDataDisk(t.Context(), "disk", capBytes)
	if err != nil {
		t.Fatal(err)
	}

	paths, err := repository.Paths("disk")
	if err != nil {
		t.Fatal(err)
	}

	path := paths.DataDisk

	want, err := DataDiskIdentityOf(path)
	if err != nil || identity != want {
		t.Fatalf("created identity = %+v, want %+v (%v)", identity, want, err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if info.Size() != capBytes {
		t.Fatalf("data disk size = %d, want %d", info.Size(), capBytes)
	}

	if _, err := repository.CreateDataDisk(t.Context(), "disk", capBytes); !errors.Is(err, os.ErrExist) {
		t.Fatalf("second CreateDataDisk() error = %v, want os.ErrExist", err)
	}
}

func TestFailedDataDiskPreparationWithOpenFileAllowsRetry(t *testing.T) {
	t.Parallel()

	repository := NewVMs(t.TempDir())

	paths, err := repository.EnsureHost(t.Context(), "retry")
	if err != nil {
		t.Fatal(err)
	}

	file, err := os.OpenFile(paths.DataDisk, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = file.Close() })

	cause := errors.New("preparation failed")
	if err := cleanupDataDisk(file, paths.DataDisk, cause); !errors.Is(err, cause) {
		t.Fatalf("cleanup error = %v, want preparation error", err)
	}

	assertDataDiskCleanupAllowsRetry(t, repository, file)
}

func TestFailedDataDiskPreparationWithClosedFileAllowsRetry(t *testing.T) {
	t.Parallel()

	repository := NewVMs(t.TempDir())

	paths, err := repository.EnsureHost(t.Context(), "retry")
	if err != nil {
		t.Fatal(err)
	}

	file, err := os.OpenFile(paths.DataDisk, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = file.Close() })
	closeDataDiskTestFile(t, file)

	cause := errors.New("preparation failed")
	if err := cleanupDataDisk(nil, paths.DataDisk, cause); !errors.Is(err, cause) {
		t.Fatalf("cleanup error = %v, want preparation error", err)
	}

	assertDataDiskCleanupAllowsRetry(t, repository, file)
}

func assertDataDiskCleanupAllowsRetry(t *testing.T, repository VMs, file *os.File) {
	t.Helper()

	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("file after cleanup = %v, want os.ErrClosed", err)
	}

	if _, err := os.Stat(file.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disk after failed preparation = %v, want os.ErrNotExist", err)
	}

	if _, err := repository.CreateDataDisk(t.Context(), "retry", 1<<20); err != nil {
		t.Fatalf("retry CreateDataDisk: %v", err)
	}
}

func closeDataDiskTestFile(t *testing.T, file *os.File) {
	t.Helper()

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDataDiskIdentityIsStableAndChangesOnReplace(t *testing.T) {
	t.Parallel()
	repository := NewVMs(t.TempDir())

	_, err := repository.CreateDataDisk(t.Context(), "disk", 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	paths, err := repository.Paths("disk")
	if err != nil {
		t.Fatal(err)
	}

	path := paths.DataDisk

	first, err := DataDiskIdentityOf(path)
	if err != nil {
		t.Fatal(err)
	}

	again, err := DataDiskIdentityOf(path)
	if err != nil || again != first {
		t.Fatalf("second identity = %+v, %v, want %+v", again, err, first)
	}

	replacement := path + ".new" // Create first, then rename, so the old inode cannot be reused.
	if err := os.WriteFile(replacement, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}

	replaced, err := DataDiskIdentityOf(path)
	if err != nil || replaced == first {
		t.Fatalf("replaced identity = %+v, %v, want different from %+v", replaced, err, first)
	}
}

func TestDataDiskIdentityOfMissingFileFails(t *testing.T) {
	t.Parallel()

	if _, err := DataDiskIdentityOf(filepath.Join(t.TempDir(), "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("DataDiskIdentityOf(missing) error = %v, want os.ErrNotExist", err)
	}
}

func TestVMStateRoundTripsDataDiskInit(t *testing.T) {
	t.Parallel()
	repository := NewVMs(t.TempDir())
	marker := &DataDiskIdentity{Device: 7, Inode: 42}
	vm := VM{Generation: 1, Processes: []ProcessIdentity{}, DataDiskInit: marker}

	if err := repository.Write(t.Context(), "disk", vm); err != nil {
		t.Fatal(err)
	}

	loaded, err := repository.Load(t.Context(), "disk")
	if err != nil || loaded.DataDiskInit == nil || *loaded.DataDiskInit != *marker {
		t.Fatalf("loaded DataDiskInit = %+v, %v, want %+v", loaded.DataDiskInit, err, marker)
	}
}

func TestLoadRejectsCorruptState(t *testing.T) {
	t.Parallel()

	repository := NewVMs(t.TempDir())

	paths, err := repository.EnsureHost(t.Context(), "corrupt")
	if err != nil {
		t.Fatal(err)
	}

	cases := []string{
		"{",
		`{"generation":1,"desired_running":true,"processes":[],"unknown":1}`,
		`{"generation":0,"desired_running":true,"processes":[]}`,
		`{"generation":1,"intent":"idle_stop","transition_id":1}`,
		`{"generation":1,"intent":"idle_stop","guest_boot_id":"boot"}`,
		`{"generation":1,"intent":"idle_stop","transition_id":1,"guest_boot_id":"boot"}`,
		`{"generation":1,"intent":"idle_stop","transition_id":1,"guest_boot_id":"boot","desired_running":true}`,
		`{"generation":1,"intent":"wake","transition_id":1,"desired_running":false}`,
		`{"generation":1,"intent":"other","transition_id":1}`,
		`{"generation":1,"control_token":"AQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`,
		`{"generation":1,"desired_running":true,"processes":[{"kind":"vm","pid":1,"start_time":1,` +
			`"executable":"relative","generation":1,"boot_session":"boot"}]}`,
	}

	for _, data := range cases {
		if err := os.WriteFile(paths.State, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := repository.Load(t.Context(), "corrupt"); err == nil {
			t.Fatalf("Load() accepted corrupt state %q", data)
		}
	}
}

func TestNamesSortsAndValidates(t *testing.T) {
	t.Parallel()

	repository := NewVMs(t.TempDir())
	for _, name := range []string{"z-host", "a-host"} {
		if _, err := repository.EnsureHost(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}

	names, err := repository.Names(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if len(names) != 2 || names[0] != "a-host" || names[1] != "z-host" {
		t.Fatalf("Names() = %v, want [a-host z-host]", names)
	}
}

func TestVerifyProcess(t *testing.T) {
	t.Parallel()

	identity, err := CaptureProcess(os.Getpid(), ProcessVM, 1)
	if err != nil {
		t.Fatal(err)
	}

	if err := VerifyProcess(identity); err != nil {
		t.Fatal(err)
	}

	identity.StartTime++
	if err := VerifyProcess(identity); !errors.Is(err, ErrProcessChanged) {
		t.Fatalf("VerifyProcess() error = %v, want ErrProcessChanged", err)
	}
}

func TestCanceledOperations(t *testing.T) {
	t.Parallel()

	repository := NewVMs(t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := repository.EnsureHost(ctx, "dev"); !errors.Is(err, context.Canceled) {
		t.Fatalf("EnsureHost() error = %v, want context.Canceled", err)
	}

	if err := repository.Write(ctx, "dev", VM{Generation: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Write() error = %v, want context.Canceled", err)
	}
}

func TestPathsRejectsUnsafeNames(t *testing.T) {
	t.Parallel()

	repository := NewVMs(t.TempDir())
	for _, name := range []string{"", ".", "..", "../vm", "vm/name", "UPPER", "-vm", "vm-"} {
		if _, err := repository.Paths(name); err == nil {
			t.Errorf("Paths(%q) succeeded", name)
		}
	}
}

func TestEnsureHostRejectsSymlink(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("Unix-only repository")
	}

	stateDir := t.TempDir()
	repository := NewVMs(stateDir)

	if err := os.Mkdir(filepath.Join(stateDir, "hosts"), 0o700); err != nil {
		t.Fatal(err)
	}

	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(stateDir, "hosts", "linked")); err != nil {
		t.Fatal(err)
	}

	if _, err := repository.EnsureHost(t.Context(), "linked"); err == nil {
		t.Fatal("EnsureHost() followed a symlink")
	}
}
