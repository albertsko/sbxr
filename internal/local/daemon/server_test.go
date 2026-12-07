package daemon

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmrun"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
)

func daemonHostStore(t *testing.T, names ...string) vmstore.Store {
	t.Helper()
	t.Setenv("SBXR_TEST_DAEMON_HOST", "1")
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t), Cache: t.TempDir()}

	for _, name := range names {
		config := vm.DefaultConfig(
			vm.Image{Ref: testImage, Digest: "sha256:" + strings.Repeat("a", 64)},
			runtime.GOARCH,
		)
		if err := store.Create(name, config, func(string, *os.File) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		for _, name := range names {
			_ = vmrun.Stop(ctx, store, name, true)
		}
	})

	return store
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonStartSurvivesDisconnect(t *testing.T) {
	store := daemonHostStore(t, "alpha")
	cancel, done := runTestDaemon(t, store)
	ctx, disconnect := context.WithCancel(t.Context())
	response := make(chan error, 1)

	go func() { _, err := (Client{Run: store.Run}).Start(ctx, "alpha", nil); response <- err }()

	if err := waitHostGate(t.Context(), store.Cache, "alpha.launched"); err != nil {
		t.Fatal(err)
	}

	disconnect()

	if err := <-response; err == nil {
		t.Fatal("disconnected client unexpectedly succeeded")
	}

	hostGate(t, store, "alpha.bind")
	hostGate(t, store, "alpha.ready")

	deadline := time.Now().Add(3 * time.Second)

	for {
		status, err := vmrun.Status(t.Context(), store, "alpha")
		if err == nil && status.State == testRunning {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("accepted start lost: %+v %v", status, err)
		}

		time.Sleep(5 * time.Millisecond)
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonAutostart(t *testing.T) {
	names := []string{"alpha", "beta", "gamma", "delta", "epsilon"}

	skipped := []string{"broken", "busy"}

	store := daemonHostStore(t, append(append([]string{}, names...), skipped...)...)
	for _, name := range append(append([]string{}, names...), skipped...) {
		config, err := store.Read(name)
		if err != nil {
			t.Fatal(err)
		}

		config.Autostart = true
		if err := store.SavePorts(name, config); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(store.State, "vms", "broken", "vm.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	busy, err := store.Lock("busy")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	cancel, done := runTestDaemon(t, store)
	deadline := time.Now().Add(3 * time.Second)

	var launched []string
	for len(launched) < 4 {
		launched = nil

		for _, name := range names {
			if _, err := os.Stat(filepath.Join(store.Cache, name+".launched")); err == nil {
				launched = append(launched, name)
			}
		}

		if time.Now().After(deadline) {
			t.Fatalf("autostart launches = %v, want four", launched)
		}

		time.Sleep(5 * time.Millisecond)
	}

	if len(launched) != 4 {
		t.Fatalf("too many concurrent boots: %v", launched)
	}

	for _, name := range skipped {
		if _, err := os.Stat(filepath.Join(store.Cache, name+".launched")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("autostart launched %s: %v", name, err)
		}
	}

	busy.Close()

	cancel()

	for _, name := range launched {
		hostGate(t, store, name+".bind")
		hostGate(t, store, name+".ready")
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(store.Cache, name+".launched"))
		if err != nil {
			continue
		}

		if string(data) != fmt.Sprintf("__vm-host %s", name) {
			t.Fatalf("autostart changed saved ports: %s", data)
		}
	}

	count := 0

	for _, name := range names {
		if _, err := os.Stat(filepath.Join(store.Cache, name+".launched")); err == nil {
			count++
		}
	}

	if count != 4 {
		t.Fatalf("queued autostart ran after shutdown: %d", count)
	}
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonDetachDrainsStarts(t *testing.T) {
	for _, terminate := range []bool{false, true} {
		t.Run(fmt.Sprintf("terminate-%t", terminate), func(t *testing.T) {
			store := daemonHostStore(t, "alpha")
			cancel, done := runTestDaemon(t, store)
			client := Client{Run: store.Run}
			started := make(chan error, 1)

			go func() { _, err := client.Start(t.Context(), "alpha", nil); started <- err }()

			if err := waitHostGate(t.Context(), store.Cache, "alpha.launched"); err != nil {
				t.Fatal(err)
			}

			if err := client.Detach(t.Context(), testVersion); err != nil {
				t.Fatal(err)
			}

			select {
			case err := <-done:
				t.Fatalf("detach abandoned pending start: %v", err)
			default:
			}

			lock, err := lockDaemon(store.Run)
			if lock != nil {
				lock.Close()
				t.Fatal("detach released ownership while a start was pending")
			}

			if !errors.Is(err, vmstore.ErrBusy) {
				t.Fatalf("pending ownership: %v", err)
			}

			if terminate {
				cancel()
			}

			hostGate(t, store, "alpha.bind")
			hostGate(t, store, "alpha.ready")

			if err := <-started; err != nil {
				t.Fatalf("accepted start: %v", err)
			}

			select {
			case err := <-done:
				if terminate && err != nil {
					t.Fatalf("termination during detach: %v", err)
				}

				if !terminate && !errors.Is(err, ErrDetached) {
					t.Fatalf("detach: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("drain did not finish")
			}

			lock, err = lockDaemon(store.Run)
			if err != nil {
				t.Fatalf("VM host inherited daemon lock: %v", err)
			}

			lock.Close()

			listener, err := listenDaemon(t.Context(), store.Run)
			if err != nil {
				t.Fatalf("VM host retained daemon socket: %v", err)
			}

			listener.Close()

			status, err := vmrun.Status(t.Context(), store, "alpha")

			want := testRunning
			if terminate {
				want = "stopped"
			}

			if err != nil || status.State != want {
				t.Fatalf("host after drain = %+v, %v, want %s", status, err, want)
			}
		})
	}
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonStartPorts(t *testing.T) {
	for _, test := range []struct {
		name  string
		ports *[]vm.Port
		want  string
	}{
		{name: "saved", ports: nil, want: "__vm-host alpha"},
		{name: "clear", ports: &[]vm.Port{}, want: "__vm-host alpha --clear-ports"},
		{
			name:  "explicit-ports",
			ports: &[]vm.Port{{HostPort: 8080, GuestPort: 80}},
			want:  "__vm-host alpha -p 127.0.0.1:8080:80/tcp",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := daemonHostStore(t, "alpha")
			hostGate(t, store, "alpha.bind")
			hostGate(t, store, "alpha.ready")

			cancel, done := runTestDaemon(t, store)
			if _, err := (Client{Run: store.Run}).Start(t.Context(), "alpha", test.ports); err != nil {
				t.Fatal(err)
			}

			data, err := os.ReadFile(filepath.Join(store.Cache, "alpha.launched"))
			if err != nil || string(data) != test.want {
				t.Fatalf("host arguments = %q, %v, want %q", data, err, test.want)
			}

			cancel()

			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonStartDeadline(t *testing.T) {
	store := daemonHostStore(t, "unready")

	cancel, done := runTestDaemon(t, store)
	defer func() { cancel(); <-done }()

	began := time.Now()
	status, err := (Client{Run: store.Run}).Start(t.Context(), "unready", nil)
	elapsed := time.Since(began)

	if err == nil || status.State == testRunning {
		t.Fatalf("unready start = %+v, %v", status, err)
	}

	if err == nil || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("HTTP startup timeout lost its reason: %v", err)
	}

	if elapsed < 74*time.Second || elapsed > 78*time.Second {
		t.Fatalf("start deadline elapsed = %s, want 75 seconds", elapsed)
	}

	lock, err := store.Lock("unready")
	if err != nil {
		t.Fatalf("timed-out host retained disk ownership: %v", err)
	}

	lock.Close()
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonShutdownReapsUnreadyStart(t *testing.T) {
	store := daemonHostStore(t, "unready")
	cancel, done := runTestDaemon(t, store)
	result := make(chan error, 1)

	go func() { _, err := (Client{Run: store.Run}).Start(t.Context(), "unready", nil); result <- err }()

	if err := waitHostGate(t.Context(), store.Cache, "unready.launched"); err != nil {
		t.Fatal(err)
	}

	began := time.Now()

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(29 * time.Second):
		t.Fatal("unready host exceeded shutdown budget")
	}

	if time.Since(began) < 24*time.Second {
		t.Fatal("unready host did not receive grace period")
	}

	if err := <-result; err == nil {
		t.Fatal("unready start succeeded during shutdown")
	}

	lock, err := store.Lock("unready")
	if err != nil {
		t.Fatalf("unready host retained disk ownership: %v", err)
	}

	lock.Close()
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonDetachCancelsAutostart(t *testing.T) {
	store := daemonHostStore(t, "live")

	config, err := store.Read("live")
	if err != nil {
		t.Fatal(err)
	}

	config.Autostart = true
	if err := store.SavePorts("live", config); err != nil {
		t.Fatal(err)
	}

	probed := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)

	serveUnix(
		t,
		filepath.Join(store.Run, "vms", "live", "ctl.sock"),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Sbxr-Version", testVersion)

			if r.URL.Path != testStatusEndpoint {
				return
			}

			probed <- struct{}{}

			<-r.Context().Done()

			canceled <- struct{}{}
		}),
	)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- Run(ctx, store, testVersion, slog.New(slog.DiscardHandler)) }()

	select {
	case <-probed:
	case <-time.After(time.Second):
		t.Fatal("autostart did not probe host")
	}

	if err := (Client{Run: store.Run}).Detach(t.Context(), testVersion); err != nil {
		t.Fatal(err)
	}

	if err := <-done; !errors.Is(err, ErrDetached) {
		t.Fatal(err)
	}

	select {
	case <-canceled:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("autostart probe outlived daemon ownership")
	}
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonAutostartFinishesInventory(t *testing.T) {
	store := daemonHostStore(t, scanLive, scanMalformed, "z-eligible")
	for _, name := range []string{scanLive, scanMalformed, "z-eligible"} {
		config, err := store.Read(name)
		if err != nil {
			t.Fatal(err)
		}

		config.Autostart = true
		if err := store.SavePorts(name, config); err != nil {
			t.Fatal(err)
		}
	}

	probed := make(chan string, 2)

	for _, name := range []string{scanLive, scanMalformed} {
		serveUnix(
			t,
			filepath.Join(store.Run, "vms", name, "ctl.sock"),
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Sbxr-Version", testVersion)

				if r.URL.Path != testStatusEndpoint {
					return
				}

				probed <- name

				if name == scanLive {
					fmt.Fprint(w, `{"state":"running"}`)
					return
				}

				fmt.Fprint(w, `{"state":123}`)
			}),
		)
	}

	hostGate(t, store, "z-eligible.bind")
	hostGate(t, store, "z-eligible.ready")
	s := newServer(store, testVersion, slog.New(slog.DiscardHandler))
	done := make(chan struct{})

	go func() { s.autostart(); close(done) }()

	for range 2 {
		select {
		case <-probed:
		case <-time.After(time.Second):
			t.Fatal("autostart skipped peer probe")
		}
	}

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("autostart did not finish scan")
	}

	for _, name := range []string{scanLive, scanMalformed} {
		if _, err := os.Stat(filepath.Join(store.Cache, name+".launched")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("autostart launched ineligible host %s: %v", name, err)
		}
	}

	if _, err := os.Stat(filepath.Join(store.Cache, "z-eligible.launched")); err != nil {
		t.Fatalf("malformed peer hid eligible VM: %v", err)
	}
}

const (
	testStatusEndpoint = "/v1/status"
	scanLive           = "a-live"
	scanMalformed      = "b-malformed"
)

const (
	testFailedWorkload = "workloadfailed"
	testWorkloadFailed = "failed"
)

func TestDaemonStartFailureHTTPStatus(t *testing.T) {
	store := daemonHostStore(t, "busy", "broken", "missingconfig", testFailedWorkload)
	t.Setenv("SBXR_TEST_REAL_HOST", "1")

	if err := os.Remove(filepath.Join(store.State, "vms", "missingconfig", "vm.json")); err != nil {
		t.Fatal(err)
	}

	hostGate(t, store, "workloadfailed.bind")
	hostGate(t, store, "workloadfailed.ready")
	lock, err := store.Lock("busy")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	s := newServer(store, testVersion, slog.New(slog.DiscardHandler))
	serveUnix(t, filepath.Join(store.Run, "daemon.sock"), s)

	for _, test := range []struct {
		name string
		code int
	}{
		{"missing", http.StatusNotFound},
		{"busy", http.StatusConflict},
		{"broken", http.StatusInternalServerError},
		{"missingconfig", http.StatusInternalServerError},
		{testFailedWorkload, http.StatusOK},
		{"closed", http.StatusServiceUnavailable},
	} {
		if test.name == "closed" {
			s.closeAdmission()
		}

		conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", filepath.Join(store.Run, "daemon.sock"))
		if err != nil {
			t.Fatal(err)
		}

		request, err := http.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			"http://daemon/v1/vms/"+test.name+"/start",
			strings.NewReader("{}"),
		)
		if err != nil {
			t.Fatal(err)
		}

		if err := request.Write(conn); err != nil {
			t.Fatal(err)
		}

		response, err := http.ReadResponse(bufio.NewReader(conn), request)
		if err != nil {
			t.Fatal(err)
		}

		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		_ = conn.Close()

		if err != nil || response.StatusCode != test.code {
			t.Errorf("%s: status=%d want=%d body=%s error=%v", test.name, response.StatusCode, test.code, body, err)
		}

		if test.name == testFailedWorkload {
			var result StartResult
			if err := json.Unmarshal(body, &result); err != nil || result.Status.Workload != testWorkloadFailed ||
				!strings.Contains(result.Error, "workload failed") {
				t.Fatalf("workload failure lost: %s (%v)", body, err)
			}
		}
	}
}

func TestStartResponseCodeMissingExecutable(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("start VM host: %w", &os.PathError{Op: "fork/exec", Path: "/missing/sbxr", Err: os.ErrNotExist})
	if code := startResponseCode(proto.Status{}, err); code != http.StatusInternalServerError {
		t.Fatalf("missing executable status=%d, want 500", code)
	}
}

func TestDaemonStartMissingVMFreshStore(t *testing.T) {
	store := daemonHostStore(t)
	t.Setenv("SBXR_TEST_REAL_HOST", "1")

	if _, err := os.Stat(filepath.Join(store.State, "vms")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fresh store unexpectedly has a VM root: %v", err)
	}

	serveUnix(t, filepath.Join(store.Run, "daemon.sock"), newServer(store, testVersion, slog.New(slog.DiscardHandler)))

	_, err := (Client{Run: store.Run}).Start(t.Context(), "missing", nil)
	if err == nil || !strings.Contains(err.Error(), "404 Not Found") {
		t.Fatalf("missing VM in fresh store: %v", err)
	}
}
