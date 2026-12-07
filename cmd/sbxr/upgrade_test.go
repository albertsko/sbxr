//nolint:paralleltest // CLI fixtures change process environment and the executable version.
package main

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/albertsko/sbxr/internal/local/vmstore"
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

const (
	upgradeStopCommand    = "stop"
	upgradeSecretCommand  = "secret"
	upgradeHelpFlag       = "--help"
	upgradeVersionFlag    = "--version"
	upgradeDetachEndpoint = "/v1/detach"
)
