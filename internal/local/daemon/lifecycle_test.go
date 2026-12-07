package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmstore"
)

func runTestDaemon(t *testing.T, store vmstore.Store) (context.CancelFunc, <-chan error) {
	t.Helper()
	return runTestDaemonLog(t, store, slog.New(slog.DiscardHandler))
}

func runTestDaemonLog(t *testing.T, store vmstore.Store, logger *slog.Logger) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)
	go func() { done <- Run(ctx, store, testVersion, logger) }()

	t.Cleanup(cancel)

	client := Client{Run: store.Run}

	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case err := <-done:
			t.Fatalf("daemon exited before serving: %v", err)
		case <-deadline.C:
			t.Fatal("daemon did not bind")
		case <-ticker.C:
			if _, _, err := client.List(t.Context()); err == nil {
				return cancel, done
			}
		}
	}
}

func TestDaemonParallelStop(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	arrived := make(chan string, 2)

	release := make(chan struct{})
	defer close(release)

	for _, name := range []string{"alpha", "beta"} {
		serveUnix(
			t,
			filepath.Join(store.Run, "vms", name, "ctl.sock"),
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Sbxr-Version", testVersion)

				if r.URL.Path == testStatusEndpoint {
					fmt.Fprint(w, `{"state":"running"}`)
					return
				}

				arrived <- name

				select {
				case <-release:
				case <-r.Context().Done():
				}
			}),
		)
	}

	cancel, done := runTestDaemon(t, store)
	cancel()

	seen := map[string]bool{}

	for range 2 {
		select {
		case name := <-arrived:
			seen[name] = true
		case <-time.After(3 * time.Second):
			t.Fatal("both hosts must receive stop before either is released")
		}
	}

	if !seen["alpha"] || !seen["beta"] {
		t.Fatalf("stop destinations: %v", seen)
	}

	release <- struct{}{}

	release <- struct{}{}

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown did not finish")
	}
}

func TestDaemonDetachStopsNoHosts(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	stopped := make(chan struct{}, 1)

	serveUnix(
		t,
		filepath.Join(store.Run, "vms", "alpha", "ctl.sock"),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Sbxr-Version", testVersion)

			if r.URL.Path == "/v1/stop" {
				stopped <- struct{}{}
			}

			fmt.Fprint(w, `{"state":"running"}`)
		}),
	)

	_, done := runTestDaemon(t, store)
	if err := (Client{Run: store.Run}).Detach(t.Context(), testVersion); err != nil {
		t.Fatalf("detach acknowledgment: %v", err)
	}

	select {
	case err := <-done:
		if !errors.Is(err, ErrDetached) {
			t.Fatalf("detach: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("detach did not finish")
	}

	select {
	case <-stopped:
		t.Fatal("detach stopped a host")
	default:
	}

	if _, err := os.Lstat(filepath.Join(store.Run, "daemon.sock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket remains: %v", err)
	}

	lock, err := lockDaemon(store.Run)
	if err != nil {
		t.Fatalf("lock retained: %v", err)
	}

	lock.Close()
}

func TestDaemonContenderPreservesSocket(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	cancel, done := runTestDaemon(t, store)

	err := Run(t.Context(), store, testVersion, slog.Default())
	if !errors.Is(err, vmstore.ErrBusy) {
		t.Fatalf("contender: %v", err)
	}

	if _, _, err := (Client{Run: store.Run}).List(t.Context()); err != nil {
		t.Fatalf("owner socket unusable: %v", err)
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDaemonStartAdmission(t *testing.T) {
	t.Parallel()
	s := newServer(
		vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)},
		testVersion,
		slog.Default(),
	)
	s.closeAdmission()

	_, err := s.start(t.Context(), "alpha", nil)
	if !errors.Is(err, errClosing) {
		t.Fatalf("start after shutdown: %v", err)
	}
}

func TestDaemonForcesAfterGrace(t *testing.T) {
	t.Parallel()

	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject-%t", reject), func(t *testing.T) {
			t.Parallel()
			store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
			graceful := make(chan struct{}, 1)
			forced := make(chan struct{}, 1)

			serveUnix(
				t,
				filepath.Join(store.Run, "vms", "alpha", "ctl.sock"),
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-Sbxr-Version", testVersion)

					if r.URL.Path == testStatusEndpoint {
						fmt.Fprint(w, `{"state":"running"}`)
						return
					}

					if r.URL.Query().Get("force") == "1" {
						forced <- struct{}{}
						return
					}

					graceful <- struct{}{}

					if reject {
						http.Error(w, "cannot stop workload", http.StatusBadGateway)
						return
					}

					<-r.Context().Done()
				}),
			)
			cancel, done := runTestDaemon(t, store)
			began := time.Now()

			cancel()

			select {
			case <-graceful:
			case <-time.After(time.Second):
				t.Fatal("graceful stop missing")
			}

			select {
			case <-forced:
			case <-time.After(28 * time.Second):
				t.Fatal("force stop missing")
			}

			if time.Since(began) < 24*time.Second {
				t.Fatal("force did not allow the 25-second grace")
			}

			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("shutdown exceeded budget")
			}
		})
	}
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonForceBeforeCancel(t *testing.T) {
	store := daemonHostStore(t, "force-pending")
	hostGate(t, store, "force-pending.bind")
	cancel, done := runTestDaemon(t, store)
	result := make(chan error, 1)

	go func() { _, err := (Client{Run: store.Run}).Start(t.Context(), "force-pending", nil); result <- err }()

	if err := waitHostGate(t.Context(), store.Cache, "force-pending.launched"); err != nil {
		t.Fatal(err)
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	<-result

	if _, err := os.Stat(filepath.Join(store.Cache, "force-pending.forced")); err != nil {
		t.Fatalf("reachable pending host killed before force delivery: %v", err)
	}
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonStoppedCorruptDefinition(t *testing.T) {
	store := daemonHostStore(t, "broken")
	if err := os.WriteFile(filepath.Join(store.State, "vms", "broken", "vm.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer

	cancel, done := runTestDaemonLog(t, store, slog.New(slog.NewTextHandler(&output, nil)))
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		<-done
		t.Fatal("stopped corrupt definition consumed shutdown grace")
	}

	if strings.Contains(output.String(), "incomplete VM shutdown") {
		t.Fatalf("stopped VM reported incomplete: %s", output.String())
	}
}

func TestDaemonCompleteDetachAcknowledgment(t *testing.T) {
	t.Parallel()

	s := newServer(vmstore.Store{}, testVersion, slog.New(slog.DiscardHandler))
	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/detach", nil)
	request.Header.Set("If-Match", `"`+testVersion+`"`)
	s.ServeHTTP(response, request)

	if response.Header().Get("Content-Length") != "0" {
		t.Fatalf("detach acknowledgment lacks complete framing: %v", response.Header())
	}
}

func TestDaemonRejectsMissingStartName(t *testing.T) {
	t.Parallel()

	s := newServer(vmstore.Store{}, testVersion, slog.New(slog.DiscardHandler))
	response := httptest.NewRecorder()
	s.ServeHTTP(
		response,
		httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/vms/start", strings.NewReader("{}")),
	)

	if response.Code != http.StatusNotFound {
		t.Fatalf("missing name routed to start: %d %s", response.Code, response.Body.String())
	}
}

func TestDaemonUnreachableHostIsIncomplete(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	lock, err := store.Lock("locked")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	if err := os.MkdirAll(filepath.Join(store.Run, "vms", "locked"), 0o700); err != nil {
		t.Fatal(err)
	}

	stopped := make(chan struct{}, 1)

	serveUnix(
		t,
		filepath.Join(store.Run, "vms", "healthy", "ctl.sock"),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Sbxr-Version", testVersion)

			stopped <- struct{}{}
		}),
	)

	var output bytes.Buffer

	s := newServer(store, testVersion, slog.New(slog.NewTextHandler(&output, nil)))
	done := make(chan struct{})

	go func() { s.shutdown(s.closeAdmission()); close(done) }()

	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("unreachable host hid healthy host from shutdown")
	}

	<-done

	if !strings.Contains(output.String(), "incomplete VM shutdown") ||
		!strings.Contains(output.String(), "name=locked") {
		t.Fatalf("unreachable locked host reported clean: %s", output.String())
	}
}

func TestDaemonReapsBeforeIncompleteProbe(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	lock, err := store.Lock("pending")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	reaped := make(chan struct{})
	canceled := make(chan struct{})
	job := &startJob{done: reaped, cancel: func() { close(canceled) }}

	go func() {
		<-canceled
		time.Sleep(500 * time.Millisecond) // Retain a real disk lock beyond the control probe's contention window.
		lock.Close()
		close(reaped)
	}()

	var output bytes.Buffer

	s := newServer(store, testVersion, slog.New(slog.NewTextHandler(&output, nil)))
	s.shutdown(map[string]*startJob{"pending": job})

	if strings.Contains(output.String(), "incomplete VM shutdown") {
		t.Fatalf("probe ran before owned start was reaped: %s", output.String())
	}
}

//nolint:paralleltest // Subprocess fixtures inherit a test-scoped environment variable.
func TestDaemonJoinsAutostartBeforeUnlock(t *testing.T) {
	store := daemonHostStore(t, "broken")
	if err := os.WriteFile(filepath.Join(store.State, "vms", "broken", "vm.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})

	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()

	logger := slog.New(slog.NewTextHandler(blockedAutostartLog{entered: entered, release: release}, nil))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- Run(ctx, store, testVersion, logger) }()

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("scan did not reach failing definition")
	}

	if err := (Client{Run: store.Run}).Detach(t.Context(), testVersion); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		t.Fatalf("daemon exited while autostart still owned work: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	lock, err := lockDaemon(store.Run)
	if lock != nil {
		lock.Close()
		t.Fatal("daemon lock released before autostart joined")
	}

	if !errors.Is(err, vmstore.ErrBusy) {
		t.Fatalf("daemon ownership: %v", err)
	}

	releaseOnce()

	if err := <-done; !errors.Is(err, ErrDetached) {
		t.Fatal(err)
	}
}

type blockedAutostartLog struct {
	entered chan struct{}
	release <-chan struct{}
}

func (w blockedAutostartLog) Write(data []byte) (int, error) {
	select {
	case w.entered <- struct{}{}:
	default:
	}

	<-w.release

	return len(data), nil
}

func TestDaemonWaitsForRunningHostForceCleanup(t *testing.T) {
	t.Parallel()

	for _, completed := range []bool{false, true} {
		t.Run(fmt.Sprintf("completed-start-%t", completed), func(t *testing.T) {
			t.Parallel()
			store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
			serveUnix(
				t,
				filepath.Join(store.Run, "vms", "running", "ctl.sock"),
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-Sbxr-Version", testVersion)

					if r.URL.Query().Get("force") != "1" {
						http.Error(w, "grace rejected", http.StatusBadGateway)
						return
					}

					select {
					case <-time.After(2 * time.Second):
					case <-r.Context().Done():
					}
				}),
			)

			var output bytes.Buffer

			s := newServer(store, testVersion, slog.New(slog.NewTextHandler(&output, nil)))
			jobs := s.closeAdmission()

			if completed {
				done := make(chan struct{})
				close(done)
				jobs["running"] = &startJob{done: done, cancel: func() { t.Error("completed start canceled") }}
			}

			s.shutdown(jobs)

			if strings.Contains(output.String(), "incomplete VM shutdown") ||
				strings.Contains(output.String(), `msg="daemon shutdown deadline exceeded"`) {
				t.Fatalf("force cleanup cut short despite remaining budget: %s", output.String())
			}
		})
	}
}

func TestDaemonMalformedControlIsIncomplete(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	lock, err := store.Lock("malformed")
	if err != nil {
		t.Fatal(err)
	}

	lock.Close()

	directory := filepath.Join(store.Run, "vms", "malformed")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(filepath.Join(directory, "missing.sock"), filepath.Join(directory, "ctl.sock")); err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer

	s := newServer(store, testVersion, slog.New(slog.NewTextHandler(&output, nil)))
	s.shutdown(s.closeAdmission())

	if !strings.Contains(output.String(), "incomplete VM shutdown") ||
		!strings.Contains(output.String(), "not a socket") {
		t.Fatalf("malformed endpoint reported stopped: %s", output.String())
	}
}

func TestDaemonRunningForceDoesNotBlockOwnedCleanup(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	lock, err := store.Lock("pending")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	reaped := make(chan struct{})
	job := &startJob{done: reaped, cancel: func() { lock.Close(); close(reaped) }}

	serveUnix(
		t,
		filepath.Join(store.Run, "vms", "running", "ctl.sock"),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Sbxr-Version", testVersion)

			if r.URL.Query().Get("force") != "1" {
				http.Error(w, "grace rejected", http.StatusBadGateway)
				return
			}

			select {
			case <-reaped:
			case <-r.Context().Done():
			}
		}),
	)

	var output bytes.Buffer

	s := newServer(store, testVersion, slog.New(slog.NewTextHandler(&output, nil)))
	s.shutdown(map[string]*startJob{"pending": job})

	if strings.Contains(output.String(), "incomplete VM shutdown") ||
		strings.Contains(output.String(), `msg="daemon shutdown deadline exceeded"`) {
		t.Fatalf("running host force reply blocked owned-start cleanup: %s", output.String())
	}
}
