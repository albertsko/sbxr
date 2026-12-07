package daemon

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmrun"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

func TestInventoryInvalidEndpoints(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"empty-status", "null-status", "invalid-state", "invalid-json", "file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}

			config := vm.DefaultConfig(
				vm.Image{Ref: testImage, Digest: "sha256:" + strings.Repeat("a", 64)},
				runtime.GOARCH,
			)
			if err := store.Create(testVM, config, func(string, *os.File) error { return nil }); err != nil {
				t.Fatal(err)
			}

			path := filepath.Join(store.Run, "vms", testVM, "ctl.sock")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}

			switch kind {
			case "file":
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(filepath.Join(store.Run, "missing"), path); err != nil {
					t.Fatal(err)
				}
			default:
				serveUnix(t, path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Sbxr-Version", testVersion)

					wire := map[string]string{
						"empty-status": `{}`, "null-status": testNull, "invalid-state": `{"state":"potato"}`,
						"invalid-json": "{",
					}[kind]
					_, _ = fmt.Fprint(w, wire)
				}))
			}

			entries, err := List(t.Context(), store)
			if err != nil || len(entries) != 1 || entries[0].State != testUnknown || entries[0].Error == "" {
				t.Fatalf("invalid endpoint: %+v %v", entries, err)
			}
		})
	}
}

func TestInventoryProbeConcurrency(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "absent"), Run: shortDirectory(t)}

	var (
		active atomic.Int32
		peak   atomic.Int32
	)

	arrived := make(chan struct{}, 16)

	release := make(chan struct{})
	defer close(release)

	for index := range 16 {
		serveUnix(
			t,
			filepath.Join(store.Run, "vms", fmt.Sprintf("vm-%02d", index), "ctl.sock"),
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := active.Add(1)
				defer active.Add(-1)

				for old := peak.Load(); n > old; old = peak.Load() {
					if peak.CompareAndSwap(old, n) {
						break
					}
				}

				arrived <- struct{}{}

				select {
				case <-release:
				case <-r.Context().Done():
				}

				w.Header().Set("X-Sbxr-Version", testVersion)
				_, _ = fmt.Fprint(w, `{"state":"running","workload":"none"}`)
			}),
		)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan struct{})

	go func() { _, _ = List(ctx, store); close(done) }()

	for range 8 {
		select {
		case <-arrived:
		case <-time.After(time.Second):
			t.Fatal("probes did not run concurrently")
		}
	}

	select {
	case <-arrived:
		t.Fatal("more than eight concurrent probes")
	case <-time.After(100 * time.Millisecond):
	}

	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled inventory did not finish")
	}

	if peak.Load() > 8 {
		t.Fatalf("peak probes = %d", peak.Load())
	}
}

func TestInventoryUnion(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}

	for _, name := range []string{
		testVM, testBroken, testLocked, testStale, testStopped, testTimeout, testUnavailable,
	} {
		config := vm.DefaultConfig(
			vm.Image{Ref: testImage, Digest: "sha256:" + strings.Repeat("a", 64)},
			runtime.GOARCH,
		)
		config.Autostart = true

		config.Ports = []vm.Port{{HostPort: 8080, GuestPort: 80}}
		if err := store.Create(name, config, func(string, *os.File) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}

	broken := filepath.Join(store.State, "vms", testBroken, "vm.json")
	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	lock, err := store.Lock(testLocked)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	for _, root := range []string{filepath.Join(store.State, "vms"), filepath.Join(store.Run, "vms")} {
		for _, name := range []string{".hidden", "INVALID"} {
			if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
				t.Fatal(err)
			}
		}

		if err := os.Symlink(filepath.Join(root, testVM), filepath.Join(root, "alias")); err != nil {
			t.Fatal(err)
		}
	}

	var stopped atomic.Bool

	for _, name := range []string{testVM, testBroken, testLiveOnly, testTimeout, testUnavailable} {
		serveUnix(
			t,
			filepath.Join(store.Run, "vms", name, "ctl.sock"),
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Sbxr-Version", testVersion)

				if name == testLiveOnly && r.Method == http.MethodPost && r.URL.Path == testStopEndpoint {
					stopped.Store(true)
				}

				switch name {
				case testTimeout:
					<-r.Context().Done()
				case testUnavailable:
					http.Error(w, "guest unavailable", http.StatusServiceUnavailable)
				default:
					_, _ = fmt.Fprint(w, `{"state":"running","workload":"none"}`)
				}
			}),
		)
	}

	stale := filepath.Join(store.Run, "vms", testStale, "ctl.sock")
	if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: stale, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	listener.SetUnlinkOnClose(false)
	listener.Close()

	started := time.Now()

	entries, err := List(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}

	if time.Since(started) > 4*time.Second {
		t.Fatal("inventory exceeded per-host deadline")
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name)
	}

	want := []string{
		testVM,
		testBroken,
		testLiveOnly,
		testLocked,
		testStale,
		testStopped,
		testTimeout,
		testUnavailable,
	}
	if !slices.Equal(names, want) {
		t.Fatalf("names = %v; want %v", names, want)
	}

	for _, entry := range entries {
		switch entry.Name {
		case testVM:
			if entry.State != testRunning || entry.Version != testVersion || entry.Error != "" || !entry.Autostart ||
				entry.Image != testImage ||
				!slices.Equal(entry.Ports, []string{"127.0.0.1:8080:80/tcp"}) {
				t.Fatalf("alpha = %+v", entry)
			}
		case testBroken:
			if entry.State != testRunning || entry.Version != testVersion ||
				!strings.Contains(entry.Error, "decode VM config") {
				t.Fatalf("malformed metadata hid live host: %+v", entry)
			}
		case testLiveOnly:
			if entry.State != testRunning || entry.Image != "" || entry.Error == "" || len(entry.Ports) != 0 {
				t.Fatalf("runtime-only = %+v", entry)
			}

			wire, err := json.Marshal(entry)
			if err != nil || !strings.Contains(string(wire), `"ports":[]`) {
				t.Fatalf("ports array = %s, %v", wire, err)
			}
		case testStale, testStopped:
			if entry.State != testStopped || entry.Error != "" {
				t.Fatalf("stopped = %+v", entry)
			}
		default:
			if entry.State != testUnknown || entry.Error == "" {
				t.Fatalf("failed probe = %+v", entry)
			}

			if entry.Name == testLocked && !strings.Contains(entry.Error, "starting or stopping") {
				t.Fatalf("busy diagnostic = %+v", entry)
			}

			if entry.Name == testUnavailable && entry.Version != testVersion {
				t.Fatalf("error response lost version: %+v", entry)
			}
		}
	}

	if _, err := os.Lstat(stale); err != nil {
		t.Fatalf("discovery removed stale socket: %v", err)
	}

	if err := vmrun.Stop(t.Context(), store, testLiveOnly, false); err != nil {
		t.Fatalf("runtime-only host not stoppable: %v", err)
	}

	if !stopped.Load() {
		t.Fatal("runtime-only host did not receive POST /v1/stop")
	}
}

func TestInventoryEnumerationError(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "vms"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := List(t.Context(), vmstore.Store{State: filepath.Join(root, "absent"), Run: root})
	if err == nil {
		t.Fatal("runtime enumeration failure hidden")
	}
}

func shortDirectory(t *testing.T) string {
	t.Helper()
	//nolint:usetesting // macOS Unix sockets require a short path.
	root, err := os.MkdirTemp("/tmp", "sx-inv-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(root) })

	return root
}

func serveUnix(t *testing.T, path string, handler http.Handler) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	done := make(chan struct{})

	go func() { _ = server.Serve(listener); close(done) }()

	t.Cleanup(func() { _ = server.Close(); <-done })
}

const (
	testVersion     = "0.2.0"
	testVM          = "alpha"
	testRunning     = "running"
	testBroken      = "broken"
	testLocked      = "locked-without-socket"
	testStale       = "stale"
	testStopped     = "stopped"
	testTimeout     = "timeout"
	testUnavailable = "unavailable"
	testLiveOnly    = "live-only"
)

const testImage = "fixture"

func TestInventoryBoundsHostDiagnostic(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	serveUnix(
		t,
		filepath.Join(store.Run, "vms", testBroken, "ctl.sock"),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Sbxr-Version", testVersion)
			_ = json.MarshalWrite(w, map[string]string{"state": strings.Repeat("\"", (1<<19)-128)})
		}),
	)
	serveUnix(
		t,
		filepath.Join(store.Run, "vms", testVM, "ctl.sock"),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Sbxr-Version", testVersion)
			_, _ = fmt.Fprint(w, `{"state":"running","workload":"none"}`)
		}),
	)
	server := newServer(store, testVersion, slog.New(slog.DiscardHandler))
	serveUnix(t, filepath.Join(store.Run, "daemon.sock"), server)

	entries, _, err := (Client{Run: store.Run}).List(t.Context())
	if err != nil {
		t.Fatalf("bad host made inventory unreadable: %v", err)
	}

	if len(entries) != 2 || entries[0].Name != testVM || entries[0].State != testRunning {
		t.Fatalf("healthy host lost: %+v", entries)
	}

	diagnostic := entries[1].Error
	if entries[1].State != testUnknown || len(diagnostic) > 4096 || !strings.HasSuffix(diagnostic, "[truncated]") {
		t.Fatalf("unbounded diagnostic: state=%s bytes=%d", entries[1].State, len(diagnostic))
	}
}

const (
	testNull         = "null"
	testUnknown      = "unknown"
	testStopEndpoint = "/v1/stop"
)

func TestInventoryCarriesHostDNS(t *testing.T) {
	t.Parallel()

	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	replies := map[string]string{
		"current": `{"state":"running","workload":"none","dns":{"mode":"auto","public_resolver":"host",` +
			`"vpn_default":true,"split_domains":[],"search_domains":[],"private_domains":[]}}`,
		"older": `{"state":"running","workload":"none"}`,
	}

	for name, reply := range replies {
		serveUnix(t, filepath.Join(store.Run, "vms", name, "ctl.sock"), http.HandlerFunc(
			func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Sbxr-Version", testVersion)
				_, _ = fmt.Fprint(w, reply)
			},
		))
	}

	entries, err := List(t.Context(), store)
	if err != nil || len(entries) != 2 {
		t.Fatalf("inventory = %+v %v", entries, err)
	}

	current, older := entries[0], entries[1]
	if current.DNS == nil || current.DNS.PublicResolver != "host" || !current.DNS.VPNDefault {
		t.Fatalf("current host DNS = %+v", current.DNS)
	}

	if older.DNS != nil || older.State != testRunning || older.Version != testVersion {
		t.Fatalf("older host entry = %+v", older)
	}
}

func TestInventoryBoundsValidHostReason(t *testing.T) {
	t.Parallel()

	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	for _, name := range []string{testVM, testBroken} {
		serveUnix(
			t,
			filepath.Join(store.Run, "vms", name, "ctl.sock"),
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Sbxr-Version", testVersion)

				reason := ""
				if name == testBroken {
					reason = strings.Repeat("界", ((1<<20)-256)/3)
				}

				_ = json.MarshalWrite(
					w,
					map[string]string{"state": testRunning, "workload": testWorkloadFailed, "reason": reason},
				)
			}),
		)
	}

	serveUnix(t, filepath.Join(store.Run, "daemon.sock"), newServer(store, testVersion, slog.New(slog.DiscardHandler)))

	entries, _, err := (Client{Run: store.Run}).List(t.Context())
	if err != nil || len(entries) != 2 {
		t.Fatalf("inventory count=%d error=%v", len(entries), err)
	}

	if entries[0].Name != testVM || entries[0].State != testRunning {
		t.Fatalf("healthy host lost: %+v", entries[0])
	}

	large := entries[1]
	if large.Name != testBroken || large.State != testRunning || large.Workload != testWorkloadFailed ||
		len(large.Reason) > 1024 || !strings.HasPrefix(large.Reason, "界") ||
		!strings.HasSuffix(large.Reason, "... [truncated]") {
		t.Fatalf("long-reason host lost or changed: %+v", large)
	}
}
