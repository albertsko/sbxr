package vmrun

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/agent"
	"github.com/albertsko/sbxr/internal/guest/workload"
	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/roots"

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
		if status.State != wantRunning || status.Workload != wantFailed {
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
		startup{Status: proto.Status{State: wantRunning, Workload: wantFailed, Reason: "missing executable"}},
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

	if err := host(
		t.Context(),
		store,
		"edited",
		io.Discard,
		nil,
	); err == nil ||
		!strings.Contains(err.Error(), "disk_gib") {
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

	if err := host(t.Context(), store, "held", io.Discard, nil); !errors.Is(err, vmstore.ErrBusy) {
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

	_, err = superviseHost(t.Context(), state, child.Process, exited, nil, nil, io.Discard, nil)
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
				nil,
			); err == nil ||
				(!strings.Contains(err.Error(), "open VM disk") && !strings.Contains(err.Error(), "hard links")) {
				t.Fatalf("aliased disk start error = %v", err)
			}
		})
	}
}

func TestPortOverrideCommit(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{
		"failed workload", overrideClear, overrideReuse, overrideBootFailure, overrideSaveFailure, overrideStopped,
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			store, saved := portStore(t)
			lock, err := store.Lock(portVMName)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()

			requested := saved

			requested.Ports = []vm.Port{{HostAddr: "127.0.0.2", HostPort: 5353, GuestPort: 53, Proto: "udp"}}
			if mode == overrideClear {
				requested.Ports = []vm.Port{}
			}

			var commit func() error
			if mode != overrideReuse {
				commit = func() error { return store.SavePorts(portVMName, requested) }
			}

			if mode == overrideSaveFailure {
				if err := os.Chmod(filepath.Join(store.State, "vms", portVMName), 0o500); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(filepath.Join(store.State, "vms", portVMName), 0o700)
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			child := exec.CommandContext(ctx, "/bin/sleep", "30")
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer child.Process.Kill()

			exited := make(chan error, 1)
			go func() { exited <- child.Wait() }()

			state := &hostControl{status: proto.Status{State: wantStarting}, stop: make(chan stopRequest)}
			initialized := make(chan startup)

			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()

			done := make(chan error, 1)

			go func() {
				_, err := superviseHost(ctx, state, child.Process, exited, nil, initialized, writer, commit)
				done <- err
			}()

			if mode == overrideStopped {
				state.stop <- stopRequest{force: true}
			} else {
				reply := startup{
					Status: proto.Status{State: wantRunning, Workload: wantFailed, Reason: "missing executable"},
				}
				if mode == overrideBootFailure {
					reply.Error = "boot rejected"
				}

				initialized <- reply
			}

			if mode == overrideBootFailure || mode == overrideSaveFailure || mode == overrideStopped {
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("failed startup reported success")
					}

					if mode == overrideSaveFailure && !strings.Contains(err.Error(), "0700") {
						t.Fatalf("lost persistence error: %v", err)
					}
				case <-time.After(3 * time.Second):
					cancel()
					<-done
					t.Fatal("failed startup did not stop/reap child")
				}

				if child.ProcessState == nil {
					t.Fatal("child not reaped")
				}
			} else {
				status, err := startupResult(reader)
				if err == nil || status.State != wantRunning || status.Workload != wantFailed {
					t.Fatalf("startup = %+v, %v", status, err)
				}

				want := requested.Ports
				if mode == overrideReuse {
					want = saved.Ports
				}

				wantSavedPorts(t, store, want)
				cancel()
				<-done
			}

			if mode == overrideSaveFailure {
				if err := os.Chmod(filepath.Join(store.State, "vms", portVMName), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			want := saved.Ports
			if mode == "failed workload" || mode == overrideClear {
				want = requested.Ports
			}

			wantSavedPorts(t, store, want)
		})
	}
}

func portStore(t *testing.T) (vmstore.Store, vm.Config) {
	t.Helper()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortRunDir(t)}
	config := vm.DefaultConfig(vm.Image{Ref: portVMName, Digest: "sha256:" + strings.Repeat("a", 64)}, runtime.GOARCH)
	config.DiskGiB = 1

	config.Ports = []vm.Port{{HostAddr: "127.0.0.1", HostPort: 8080, GuestPort: 80, Proto: "tcp"}}
	if err := store.Create(portVMName, config, func(string, *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}

	return store, config
}

func wantSavedPorts(t *testing.T, store vmstore.Store, want []vm.Port) {
	t.Helper()

	config, err := store.Read(portVMName)
	if err != nil || !slices.Equal(config.Ports, want) {
		t.Fatalf("saved ports = %+v, %v; want %+v", config.Ports, err, want)
	}
}

func TestPortOverrideFailures(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"bind", overrideBusy, "validation", "boot"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			store, saved := portStore(t)

			listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			requested := []vm.Port{
				{
					HostAddr:  "127.0.0.1",
					HostPort:  uint16(listener.Addr().(*net.TCPAddr).Port),
					GuestPort: 80,
					Proto:     "tcp",
				},
			}
			wantError := "publish tcp"

			if mode == overrideBusy {
				lock, err := store.Lock(portVMName)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()

				wantError = "VM is busy"
			}

			if mode == "validation" {
				requested[0].GuestPort = 0
				wantError = "between 1 and 65535"
			}

			if mode == "boot" {
				listener.Close()

				wantError = "VM child exited"
			}

			var wire bytes.Buffer

			err = host(t.Context(), store, portVMName, &wire, &requested)
			if err == nil || !strings.Contains(err.Error(), wantError) {
				t.Fatalf("%s: %v; want %q", mode, err, wantError)
			}

			wantSavedPorts(t, store, saved.Ports)

			if _, err := startupResult(&wire); err == nil || !strings.Contains(err.Error(), wantError) {
				t.Fatalf("startup lost error: %v", err)
			}

			lock, err := store.Lock(portVMName)
			if mode != overrideBusy {
				if err != nil {
					t.Fatalf("failure leaked lock: %v", err)
				}

				lock.Close()
			}
		})
	}
}

func TestPortOverrideHostArguments(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		ports *[]vm.Port
		want  []string
	}{
		{nil, []string{testHostRole, portVMName}},
		{&[]vm.Port{}, []string{testHostRole, portVMName, "--clear-ports"}},
		{
			&[]vm.Port{{HostAddr: "::1", HostPort: 8080, GuestPort: 80}, {HostPort: 5353, GuestPort: 53, Proto: "udp"}},
			[]string{testHostRole, portVMName, "-p", "[::1]:8080:80/tcp", "-p", "127.0.0.1:5353:53/udp"},
		},
	} {
		got, err := hostArguments(portVMName, test.ports)
		if err != nil || !slices.Equal(got, test.want) {
			t.Fatalf("host arguments = %v, %v; want %v", got, err, test.want)
		}
	}
}

const (
	wantFailed          = "failed"
	overrideClear       = "clear"
	overrideReuse       = "reuse"
	overrideBootFailure = "boot failure"
	overrideSaveFailure = "save failure"
	overrideStopped     = "stop before ready"
	portVMName          = "ports"
	overrideBusy        = "busy"
)

func TestSaveFailureSurvivesCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	child := exec.CommandContext(t.Context(), "/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()

	exited := make(chan error, 1)
	reaped := make(chan struct{})
	releaseExit := make(chan struct{})

	t.Cleanup(func() {
		select {
		case <-releaseExit:
		default:
			close(releaseExit)
		}
	})

	go func() {
		err := child.Wait()

		close(reaped)
		<-releaseExit

		exited <- err
	}()

	state := &hostControl{status: proto.Status{State: wantStarting}, stop: make(chan stopRequest)}

	initialized := make(chan startup, 1)
	initialized <- startup{Status: proto.Status{State: wantRunning}}

	persistenceError := errors.New("save VM ports: injected disk failure")

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()

	done := make(chan error, 1)

	go func() {
		reported, err := superviseHost(ctx, state, child.Process, exited, nil, initialized, writer, func() error {
			cancel()
			return persistenceError
		})
		if !reported {
			_ = reportStartup(writer, startup{Error: err.Error()})
		}

		done <- err
	}()

	<-reaped
	// Hold the exit notification while cancellation is ready, as when reaping is delayed.
	select {
	case err := <-done:
		t.Fatalf("returned before child exit notification: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	close(releaseExit)

	err = <-done
	if !errors.Is(err, persistenceError) {
		t.Fatalf("lost persistence error after cancellation: %v", err)
	}

	if _, err := startupResult(reader); err == nil || !strings.Contains(err.Error(), persistenceError.Error()) {
		t.Fatalf("startup lost persistence error: %v", err)
	}
}

func TestGuestTrustBundleHostInitialization(t *testing.T) {
	t.Parallel()

	for _, invalid := range []bool{false, true} {
		t.Run(map[bool]string{false: "nil-ca", true: "invalid-ca"}[invalid], func(t *testing.T) {
			t.Parallel()
			//nolint:usetesting // Keep the Unix socket below the macOS sockaddr_un limit.
			dir, err := os.MkdirTemp("/tmp", "sx-trust-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)

			socket := filepath.Join(dir, "agent.sock")

			listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			root := t.TempDir()

			certs := filepath.Join(root, "etc", "ssl")
			if err := os.MkdirAll(certs, 0o755); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(filepath.Join(certs, "cert.pem"), roots.PEM(), 0o444); err != nil {
				t.Fatal(err)
			}

			server := agent.New(agent.Config{Workload: workload.New(root, nil)})

			done := make(chan error, 1)
			go func() { done <- server.Serve(ctx, listener) }()

			defer func() { cancel(); <-done }()

			config := vm.DefaultConfig(
				vm.Image{Ref: "trust-fixture", Digest: "sha256:" + strings.Repeat("a", 64)},
				runtime.GOARCH,
			)

			var ca []byte
			if invalid {
				ca = []byte("invalid CA")
			}

			status, err := initializeGuest(ctx, guestclient.New(socket), "demo", config, ca, socket)
			if invalid {
				if err == nil || !strings.Contains(err.Error(), "VM CA must contain exactly one public certificate") {
					t.Fatalf("invalid trust boot = %#v %v", status, err)
				}

				return
			}

			if err != nil || status.State != "running" || status.Workload != "none" {
				t.Fatalf("nil trust boot = %#v %v", status, err)
			}
		})
	}
}

func TestHostRejectsCredentialsBeforeDiskAccess(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortRunDir(t)}
	cfg := vm.DefaultConfig(
		vm.Image{Ref: "credential-fixture", Digest: "sha256:" + strings.Repeat("a", 64)},
		runtime.GOARCH,
	)

	cfg.Credentials = []vm.Credential{{Host: "api.example", Secret: "token"}}
	if err := store.Create("alpha", cfg, func(string, *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}

	disk := filepath.Join(store.State, "vms", "alpha", "disk.raw")
	if err := os.Remove(disk); err != nil {
		t.Fatal(err)
	}

	override := []vm.Port{{HostPort: 8080, GuestPort: 80}}

	var ready bytes.Buffer

	err := host(t.Context(), store, "alpha", &ready, &override)
	if err == nil || !strings.Contains(err.Error(), "credentials are not supported until P3") {
		t.Fatalf("start guard: %v", err)
	}

	after, err := store.Read("alpha")
	if err != nil || len(after.Ports) != 0 {
		t.Fatalf("failed start changed ports: %+v %v", after.Ports, err)
	}

	lock, err := store.Lock("alpha")
	if err != nil {
		t.Fatal(err)
	}

	lock.Close()
}
