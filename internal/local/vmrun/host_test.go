package vmrun

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	wantRunning    = "running"
	wantStarting   = "starting"
	wantNoWorkload = "none"
)

func TestStartWaitsForWorkloadResult(t *testing.T) {
	t.Parallel()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()

	done := make(chan error, 1)

	go func() {
		status, err := startupResult(reader)
		if status.State != wantRunning || status.Workload != "failed" {
			done <- &statusError{status}
			return
		}

		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("start returned before workload result: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	if err := guestapi.WriteFrame(
		writer,
		startup{Status: proto.Status{State: wantRunning, Workload: "failed", Reason: "missing executable"}},
	); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "missing") {
			t.Fatalf("start error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("start did not return launch result")
	}
}

type statusError struct{ status proto.Status }

func (e *statusError) Error() string {
	return "unexpected status: " + e.status.State + "/" + e.status.Workload
}

func TestHostRejectsDiskSize(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortRunDir(t)}
	cfg := vm.DefaultConfig(vm.Image{Ref: "fixture", Digest: "sha256:" + strings.Repeat("a", 64)}, runtime.GOARCH)

	cfg.DiskGiB = 1
	if err := store.Create("edited", cfg, func(_ string, _ *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}

	if err := os.Truncate(filepath.Join(store.State, "vms", "edited", "disk.raw"), 1024); err != nil {
		t.Fatal(err)
	}

	if err := host(t.Context(), store, "edited", io.Discard); err == nil || !strings.Contains(err.Error(), "disk_gib") {
		t.Fatalf("edited disk start error = %v", err)
	}
}

func TestRuntimePreservesNonSocket(t *testing.T) {
	t.Parallel()
	run := t.TempDir()

	path := filepath.Join(run, "ctl.sock")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := prepareSockets(run)

	data, _ := os.ReadFile(path)
	if err == nil || string(data) != "keep" {
		t.Fatalf("non-socket overwritten: error %v, content %q", err, data)
	}
}

func TestBusyHostPreservesSocketAndDisk(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := vmstore.Store{State: filepath.Join(root, "state"), Run: filepath.Join(root, "run")}
	lock, err := store.Lock("held")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	run := filepath.Join(store.Run, "vms", "held")
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(run, "ctl.sock")
	if err := os.WriteFile(path, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := host(t.Context(), store, "held", io.Discard); !errors.Is(err, vmstore.ErrBusy) {
		t.Fatalf("start during ownership: %v", err)
	}

	if err := store.Remove("held"); !errors.Is(err, vmstore.ErrBusy) {
		t.Fatalf("rm during startup: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil || string(data) != "live" {
		t.Fatalf("busy start removed socket: %q, %v", data, err)
	}
}

//nolint:paralleltest // Concurrent fork briefly inherits descriptors before exec closes them.
func TestForceStopReapsInheritedWriter(t *testing.T) {
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state")}
	lock, err := store.Lock("held")
	if err != nil {
		t.Fatal(err)
	}

	child := exec.CommandContext(t.Context(), "/bin/sleep", "30")

	child.ExtraFiles = []*os.File{lock}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()

	lock.Close()

	if other, err := store.Lock("held"); err == nil {
		other.Close()
		t.Fatal("child lost inherited ownership")
	}

	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()

	state := &hostControl{stop: make(chan stopRequest, 1)}
	state.stop <- stopRequest{force: true}

	_, err = superviseHost(t.Context(), state, child.Process, exited, nil, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "stopped before startup") {
		t.Fatalf("forced startup error: %v", err)
	}

	if child.ProcessState == nil {
		t.Fatal("stop returned before reaping child")
	}

	other, err := store.Lock("held")
	if err != nil {
		t.Fatalf("stopped child retained ownership: %v", err)
	}

	other.Close()
}

func TestControlRepliesCarryVersion(t *testing.T) {
	t.Parallel()

	done := make(chan struct{})
	close(done)
	control := &hostControl{status: proto.Status{State: wantStarting, Workload: "pending"}, done: done}

	for _, path := range []string{"/v1/status", "/missing", "/v1/stop"} {
		method := http.MethodGet
		if path == "/v1/stop" {
			method = http.MethodPost
		}

		request := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		reply := httptest.NewRecorder()
		control.ServeHTTP(reply, request)

		if got := reply.Header().Get("X-Sbxr-Version"); got != Version {
			t.Fatalf("%s version=%q", path, got)
		}
	}
}

func TestRuntimePreservesLiveSocket(t *testing.T) {
	t.Parallel()
	// macOS Unix socket paths must fit sockaddr_un.
	//nolint:usetesting // macOS sockaddr_un needs a short path.
	run, err := os.MkdirTemp("/tmp", "sx-live-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(run)

	path := filepath.Join(run, "ctl.sock")

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	if err := prepareSockets(run); err == nil {
		t.Fatal("live socket was treated as stale")
	}

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", path)
	if err != nil {
		t.Fatalf("live socket removed: %v", err)
	}

	conn.Close()
}

//nolint:paralleltest // Concurrent fork briefly inherits descriptors before exec closes them.
func TestRuntimeRemovesStaleSocket(t *testing.T) {
	//nolint:usetesting // macOS sockaddr_un needs a short path.
	run, err := os.MkdirTemp("/tmp", "sx-stale-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(run)

	path := filepath.Join(run, "ctl.sock")

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	listener.SetUnlinkOnClose(false)
	listener.Close()

	if err := prepareSockets(run); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale socket remains: %v", err)
	}
}

func TestNormalChildProcessMode(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	executable := filepath.Join(root, "child")
	if err := os.WriteFile(
		executable,
		[]byte("#!/bin/sh\nprintf '%s' \"$2\" > \"$0.mode\"\ncat <&3 >/dev/null\n"),
		0o700,
	); err != nil {
		t.Fatal(err)
	}

	store := vmstore.Store{State: filepath.Join(root, "state")}
	lock, err := store.Lock("mode")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	child, release, err := launchChild(t.Context(), executable, "normal", lock, vmm.Config{Cmdline: "sbxr.mode=normal"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(executable + ".mode")
	if err != nil || string(data) != "normal" {
		t.Fatalf("normal child mode=%q error=%v", data, err)
	}
}

func TestStartupDetachesCancellationAtResult(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer
	if err := guestapi.WriteFrame(
		&wire,
		startup{Status: proto.Status{State: wantRunning, Workload: wantNoWorkload}},
	); err != nil {
		t.Fatal(err)
	}

	detached := false

	status, err := awaitStartup(&wire, func() bool { detached = true; return true })
	if err != nil || status.State != wantRunning {
		t.Fatalf("startup=%+v error=%v", status, err)
	}

	if !detached {
		t.Fatal("running result still owns startup cancellation")
	}
}

func shortRunDir(t *testing.T) string {
	t.Helper()

	//nolint:usetesting // macOS Unix sockets require a short path.
	run, err := os.MkdirTemp("/tmp", "sbxr-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(run) })

	return run
}

func TestHostRejectsAliasedDisk(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortRunDir(t)}
			cfg := vm.DefaultConfig(
				vm.Image{Ref: "alias-fixture", Digest: "sha256:" + strings.Repeat("a", 64)},
				runtime.GOARCH,
			)

			cfg.DiskGiB = 1
			for _, name := range []string{"original", "alias"} {
				if err := store.Create(name, cfg, func(_ string, _ *os.File) error { return nil }); err != nil {
					t.Fatal(err)
				}
			}

			original := filepath.Join(store.State, "vms", "original", "disk.raw")
			if err := os.Truncate(original, 1024); err != nil {
				t.Fatal(err)
			}

			alias := filepath.Join(store.State, "vms", "alias", "disk.raw")
			if err := os.Remove(alias); err != nil {
				t.Fatal(err)
			}

			link := os.Link
			if kind == "symlink" {
				link = os.Symlink
			}

			if err := link(original, alias); err != nil {
				t.Fatal(err)
			}

			if err := host(
				t.Context(),
				store,
				"alias",
				io.Discard,
			); err == nil ||
				(!strings.Contains(err.Error(), "open VM disk") && !strings.Contains(err.Error(), "hard links")) {
				t.Fatalf("aliased disk start error = %v", err)
			}
		})
	}
}
