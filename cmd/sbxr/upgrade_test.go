//nolint:paralleltest // CLI fixtures change process environment and the executable version.
package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/unit"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/spf13/cobra"
)

func upgradeCLI(t *testing.T) vmstore.Store {
	t.Helper()

	previous := version
	version = "0.2.1"

	t.Cleanup(func() { version = previous })

	return daemonTestStore(t)
}

func TestOfflineCommandUpgradeFailure(t *testing.T) {
	for _, args := range [][]string{
		{upgradeSecretCommand, "ls"},
		{"vm", upgradeStopCommand, daemonTestVM},
		{"vm", "exec", daemonTestVM, "true"},
	} {
		t.Run(strings.Join(args, "-"), func(t *testing.T) {
			store := upgradeCLI(t)

			var detaches atomic.Int32

			daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Sbxr-Version", "0.2.0")

				if r.URL.Path == upgradeDetachEndpoint {
					detaches.Add(1)
					http.Error(w, "upgrade unavailable", http.StatusInternalServerError)

					return
				}

				io.WriteString(w, "[]")
			})

			var output, diagnostics strings.Builder

			err := run(args, &output, &diagnostics)
			if detaches.Load() != 1 || !strings.Contains(diagnostics.String(), "upgrade unavailable") {
				t.Fatalf("upgrade attempts=%d diagnostics=%q error=%v", detaches.Load(), diagnostics.String(), err)
			}

			if args[0] == upgradeSecretCommand && err != nil {
				t.Fatalf("offline secret list blocked: %v", err)
			}

			if args[0] == "vm" && (err == nil || strings.Contains(err.Error(), "upgrade unavailable")) {
				t.Fatalf("direct command must reach its missing VM: %v", err)
			}
		})
	}
}

func TestUpgradeStartFailure(t *testing.T) {
	store := upgradeCLI(t)

	var starts, detaches atomic.Int32

	daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sbxr-Version", "0.2.0")

		switch r.URL.Path {
		case upgradeDetachEndpoint:
			detaches.Add(1)
			http.Error(w, "upgrade unavailable", http.StatusInternalServerError)
		case "/v1/status":
			io.WriteString(w, "[]")
		default:
			starts.Add(1)
			io.WriteString(w, `{"status":{"state":"running"}}`)
		}
	})

	err := run([]string{"vm", daemonStartCommand, daemonTestVM}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "upgrade unavailable") || starts.Load() != 0 ||
		detaches.Load() != 1 {
		t.Fatalf("start after failed upgrade: %v starts=%d detaches=%d", err, starts.Load(), detaches.Load())
	}
}

func TestUpgradePreflightValidation(t *testing.T) {
	store := upgradeCLI(t)

	var requests atomic.Int32

	daemonTestServer(t, store, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("X-Sbxr-Version", "0.2.0")
		io.WriteString(w, "[]")
	})

	for _, args := range [][]string{
		{upgradeVersionFlag},
		{upgradeHelpFlag},
		{"help", "vm"},
		{"completion", "bash"},
		{"vm", daemonStartCommand},
		{"vm", daemonStartCommand, daemonTestVM, "--unknown"},
		{"vm", daemonStartCommand, daemonTestVM, "-p", "bad"},
		{"vm", daemonStartCommand, daemonTestVM, "-p", daemonPublishedPort, daemonClearPortsFlag},
		{"vm", daemonStartCommand, "../bad"},
		{upgradeSecretCommand, "ls", "unexpected"},
	} {
		_ = run(args, io.Discard, io.Discard)
	}

	if requests.Load() != 0 {
		t.Fatalf("non-executing commands probed daemon %d times", requests.Load())
	}
}

func TestUpgradeFailureStillStopsHost(t *testing.T) {
	store := upgradeCLI(t)
	daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sbxr-Version", "0.2.0")

		if r.URL.Path == upgradeDetachEndpoint {
			http.Error(w, "upgrade unavailable", http.StatusInternalServerError)
			return
		}

		io.WriteString(w, "[]")
	})

	dir := filepath.Join(store.Run, "vms", daemonTestVM)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, "ctl.sock"))
	if err != nil {
		t.Fatal(err)
	}

	var stopped atomic.Bool

	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sbxr-Version", "0.2.0")

		if r.URL.Path == "/v1/stop" {
			stopped.Store(true)
		}
	})}

	t.Cleanup(func() { server.Close() })

	go func() { _ = server.Serve(listener) }()

	var diagnostics strings.Builder
	if err := run([]string{"vm", upgradeStopCommand, daemonTestVM}, io.Discard, &diagnostics); err != nil {
		t.Fatal(err)
	}

	if !stopped.Load() || !strings.Contains(diagnostics.String(), "upgrade unavailable") {
		t.Fatalf("stop=%t diagnostics=%q", stopped.Load(), diagnostics.String())
	}
}

func TestUpgradeEnsureDaemon(t *testing.T) {
	store := upgradeCLI(t)
	daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sbxr-Version", "0.2.0")

		if r.URL.Path == upgradeDetachEndpoint {
			http.Error(w, "old native binary", http.StatusInternalServerError)
			return
		}

		io.WriteString(w, "[]")
	})

	_, err := ensureDaemon(t.Context(), store, nil)
	if err == nil || !strings.Contains(err.Error(), "old native binary") {
		t.Fatalf("ensureDaemon accepted older binary: %v", err)
	}
}

func TestUpgradeEnsureDaemonObservedDisappears(t *testing.T) {
	store := upgradeCLI(t)
	socket := filepath.Join(store.Run, "daemon.sock")

	var (
		readiness   atomic.Bool
		replacement atomic.Int32
		replacing   sync.WaitGroup
	)

	defer replacing.Wait()

	daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
		if readiness.Swap(true) {
			t.Errorf("observed daemon request after it disappeared: %s %s", r.Method, r.URL.Path)
			return
		}

		// The observed daemon disappears after it answers readiness and before the version check.
		if err := os.Remove(socket); err != nil {
			t.Error(err)
		}

		replacing.Go(func() {
			time.Sleep(100 * time.Millisecond) // The CLI must wait for the replacement.
			serveNewerDaemon(t, socket, &replacement)
		})

		w.Header().Set("X-Sbxr-Version", "0.2.0")
		io.WriteString(w, "{}")
	})

	if _, err := ensureDaemon(t.Context(), store, nil); err != nil {
		t.Fatal(err)
	}

	if replacement.Load() == 0 {
		t.Fatal("ensureDaemon returned before the replacement answered")
	}
}

func TestUpgradeStartReadinessInterrupted(t *testing.T) {
	store := upgradeCLI(t)
	socket := filepath.Join(store.Run, "daemon.sock")

	var (
		dropped     atomic.Bool
		replacement atomic.Int32
		replacing   sync.WaitGroup
	)

	defer replacing.Wait()

	manager := newTestDaemonUnit(t, store, func() {
		daemonTestServer(t, store, func(_ http.ResponseWriter, r *http.Request) {
			if dropped.Swap(true) {
				t.Errorf("started daemon request after it detached: %s %s", r.Method, r.URL.Path)
				return
			}

			// Another CLI detaches the started daemon during the first readiness probe.
			if err := os.Remove(socket); err != nil {
				t.Error(err)
			}

			replacing.Go(func() {
				time.Sleep(100 * time.Millisecond) // Start must keep waiting through the missing socket.
				serveNewerDaemon(t, socket, &replacement)
			})

			panic(http.ErrAbortHandler)
		})
	})

	if _, err := ensureDaemon(t.Context(), store, manager); err != nil {
		t.Fatal(err)
	}

	if replacement.Load() == 0 {
		t.Fatal("ensureDaemon returned before the replacement answered")
	}
}

func TestUpgradeStartReadinessOlderDaemonWithoutStatus(t *testing.T) {
	store := upgradeCLI(t)

	var (
		detached    atomic.Bool
		replacement atomic.Int32
	)

	manager := newTestDaemonUnit(t, store, func() {
		daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
			if detached.Load() {
				replacement.Add(1)
				w.Header().Set("X-Sbxr-Version", "0.2.1")
				io.WriteString(w, "{}")

				return
			}

			w.Header().Set("X-Sbxr-Version", "0.2.0")

			if r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}

			detached.Store(true)
			w.WriteHeader(http.StatusAccepted)
		})
	})

	if _, err := ensureDaemon(t.Context(), store, manager); err != nil || !detached.Load() || replacement.Load() == 0 {
		t.Fatalf("older daemon without status route: detached=%t error=%v", detached.Load(), err)
	}
}

func TestUpgradePreflightSkipsUninstallAndHiddenCommands(t *testing.T) {
	root := &cobra.Command{Use: "sbxr"}
	root.AddCommand(vmCommand(), vmChildCommand(), hostCommand(), daemonCommand(), daemonControlCommand())

	paths := [][]string{{"daemon", "uninstall"}, {daemonProcessCommand}, {"__vm"}, {"__vm-host"}, {"vm", "stop"}}
	before := make([]uintptr, len(paths))

	for i, path := range paths {
		command, _, err := root.Find(path)
		if err != nil || command.RunE == nil {
			t.Fatalf("find %v: %v", path, err)
		}

		before[i] = reflect.ValueOf(command.RunE).Pointer()
	}

	addUpgradePreflight(root)

	for i, path := range paths {
		command, _, _ := root.Find(path)
		wrapped := reflect.ValueOf(command.RunE).Pointer() != before[i]

		if want := path[0] == "vm"; wrapped != want {
			t.Errorf("%v preflight wrapped = %t, want %t", path, wrapped, want)
		}
	}
}

// testDaemonUnit is an installed native unit whose start runs a test daemon.
type testDaemonUnit struct {
	path  string
	start func()
}

func (u testDaemonUnit) Path() string { return u.path }

func (testDaemonUnit) Status(context.Context) (unit.Status, error) {
	return unit.Status{Installed: true, Loaded: true, Running: false, PID: 0}, nil
}

func (u testDaemonUnit) Start(context.Context) error {
	u.start()
	return nil
}

func newTestDaemonUnit(t *testing.T, store vmstore.Store, start func()) testDaemonUnit {
	t.Helper()

	path := filepath.Join(store.State, "daemon.unit")
	if err := os.MkdirAll(store.State, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	return testDaemonUnit{path: path, start: start}
}

// serveNewerDaemon serves the CLI version at socket until the test ends and counts its requests.
func serveNewerDaemon(t *testing.T, socket string, requests *atomic.Int32) {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Error(err)
		return
	}

	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("X-Sbxr-Version", "0.2.1")
		io.WriteString(w, "{}")
	})}

	t.Cleanup(func() { _ = server.Close() })

	go func() { _ = server.Serve(listener) }()
}

const (
	upgradeStopCommand    = "stop"
	upgradeSecretCommand  = "secret"
	upgradeHelpFlag       = "--help"
	upgradeVersionFlag    = "--version"
	upgradeDetachEndpoint = "/v1/detach"
)
