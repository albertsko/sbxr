//nolint:paralleltest // These CLI tests share process environment through daemonTestStore.
package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/unit"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
)

const (
	daemonHomeEnv        = "HOME"
	daemonStateEnv       = "XDG_STATE_HOME"
	daemonProcessCommand = "__daemon"
	daemonTestVM         = "example"
	daemonStartCommand   = "start"
	daemonClearPortsFlag = "--clear-ports"
	daemonPublishedPort  = "8080:80"
)

func daemonTestStore(t *testing.T) vmstore.Store {
	t.Helper()
	//nolint:usetesting // macOS Unix sockets require short private paths.
	root, err := os.MkdirTemp("/tmp", "sx-cli-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(root) })

	for key, value := range map[string]string{
		daemonHomeEnv: root, "XDG_CONFIG_HOME": root + "/config", daemonStateEnv: root + "/state",
		"XDG_CACHE_HOME": root + "/cache", "XDG_RUNTIME_DIR": root + "/run",
	} {
		t.Setenv(key, value)
	}

	store, err := commandStore()
	if err != nil {
		t.Fatal(err)
	}

	return store
}

func daemonTestServer(t *testing.T, store vmstore.Store, handler http.HandlerFunc) {
	t.Helper()

	if err := os.MkdirAll(store.Run, 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(store.Run, "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}

	server := &http.Server{Handler: handler}

	t.Cleanup(func() { _ = server.Close() })

	go func() { _ = server.Serve(listener) }()
}

func TestStartRequiresDaemon(t *testing.T) {
	store := daemonTestStore(t)

	err := run([]string{"vm", daemonStartCommand, daemonTestVM}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "sbxr daemon install") {
		t.Fatalf("missing daemon: %v", err)
	}

	if _, err := os.Stat(filepath.Join(store.Run, "vms")); !os.IsNotExist(err) {
		t.Fatalf("start created host runtime: %v", err)
	}
}

func TestDaemonStartPorts(t *testing.T) {
	for _, test := range []struct {
		name  string
		flags []string
		body  string
	}{
		{"reuse", nil, `{}`},
		{"clear", []string{daemonClearPortsFlag}, `{"ports":[]}`},
		{
			"explicit",
			[]string{"-p", daemonPublishedPort},
			`{"ports":[{"host_addr":"127.0.0.1","host_port":8080,"guest_port":80,"proto":"tcp"}]}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := daemonTestStore(t)

			var starts atomic.Int32

			daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Sbxr-Version", "test")

				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `[]`)
					return
				}

				starts.Add(1)

				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != test.body || r.URL.Path != "/v1/vms/example/start" {
					t.Errorf("start request: %s %s %v", r.URL.Path, body, err)
				}

				_, _ = io.WriteString(w, `{"status":{"state":"running","workload":"failed"},"error":"workload failed"}`)
			})

			err := run(append([]string{"vm", daemonStartCommand, daemonTestVM}, test.flags...), io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "workload failed") || starts.Load() != 1 {
				t.Fatalf("start: %v, requests=%d", err, starts.Load())
			}
		})
	}
}

func TestDaemonStartLostResponse(t *testing.T) {
	store := daemonTestStore(t)

	var starts atomic.Int32

	daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sbxr-Version", "test")

		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `[]`)
			return
		}

		starts.Add(1)

		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})

	err := run([]string{"vm", daemonStartCommand, daemonTestVM}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "start may have completed") ||
		!strings.Contains(err.Error(), "vm ls") ||
		starts.Load() != 1 {
		t.Fatalf("lost reply: %v requests=%d", err, starts.Load())
	}
}

func TestDaemonProtocolErrorDoesNotStartUnit(t *testing.T) {
	store := daemonTestStore(t)
	daemonTestServer(t, store, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `[]`) })

	err := run([]string{"vm", daemonStartCommand, daemonTestVM}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "missing version") || strings.Contains(err.Error(), "install") {
		t.Fatalf("protocol failure: %v", err)
	}
}

func TestListUsesDaemonInventory(t *testing.T) {
	store := daemonTestStore(t)
	daemonTestServer(t, store, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Sbxr-Version", "test")
		_, _ = io.WriteString(
			w,
			`[{"name":"remote","state":"running","workload":"none","autostart":false,`+
				`"image":"fixture","ports":[],"version":"v1","error":"control unavailable"}]`,
		)
	})

	var output, diagnostics strings.Builder
	if err := run([]string{"vm", "ls"}, &output, &diagnostics); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(output.String(), "remote") ||
		!strings.Contains(diagnostics.String(), "remote: control unavailable") {
		t.Fatalf("list output=%s diagnostics=%s", &output, &diagnostics)
	}
}

func TestDirectControlWithoutDaemon(t *testing.T) {
	store := daemonTestStore(t)

	dir := filepath.Join(store.Run, "vms", daemonTestVM)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, "ctl.sock"))
	if err != nil {
		t.Fatal(err)
	}

	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sbxr-Version", "test")

		if r.URL.Path == "/v1/stop" {
			return
		}

		if r.URL.Path != "/v1/exec" {
			t.Errorf("unexpected direct request: %s", r.URL.Path)
			return
		}

		_, _ = io.Copy(io.Discard, r.Body)

		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		_, _ = buf.WriteString(
			"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + proto.ExecUpgrade +
				"\r\nX-Sbxr-Version: test\r\n\r\n",
		)
		_ = buf.Flush()
		_ = proto.WriteExecFrame(conn, proto.ExecFrame{Type: 6, Data: []byte{0, 0, 0, 7}})
	})}

	t.Cleanup(func() { _ = server.Close() })

	go func() { _ = server.Serve(listener) }()

	command := execCommand()
	command.SetContext(t.Context())
	command.SetIn(strings.NewReader(""))
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	err = runExec(command, []string{daemonTestVM, "false"})

	status, ok := errors.AsType[commandExitError](err)
	if !ok || status != 7 {
		t.Fatalf("direct exec exit: %v", err)
	}

	for range 2 {
		if err := run([]string{"vm", "stop", daemonTestVM}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDaemonProbeHonorsDeadline(t *testing.T) {
	store := daemonTestStore(t)
	daemonTestServer(t, store, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	_, err := ensureDaemon(ctx, store, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bounded probe: %v", err)
	}
}

func TestStartValidatesNameBeforeDaemon(t *testing.T) {
	daemonTestStore(t)

	err := run([]string{"vm", daemonStartCommand, "../invalid"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "VM name") {
		t.Fatalf("name validation: %v", err)
	}
}

func TestListFallbackKeepsDamagedRow(t *testing.T) {
	store := daemonTestStore(t)

	dir := filepath.Join(store.State, "vms", "broken")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "vm.json"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}

	var output strings.Builder
	if err := run([]string{"vm", "ls", daemonJSONFlag}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(output.String(), `"name":"broken"`) ||
		!strings.Contains(output.String(), `"state":"unknown"`) ||
		!strings.Contains(output.String(), `"error":"`) {
		t.Fatalf("damaged inventory: %s", &output)
	}
}

func TestEnsureDaemonStartsInstalledUnit(t *testing.T) {
	if runtime.GOOS != secretDarwin {
		t.Skip("darwin launchd test")
	}

	store := daemonTestStore(t)

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	manager, err := unit.New(unit.Options{
		Executable: executable,
		Home:       os.Getenv(daemonHomeEnv),
		ConfigHome: os.Getenv("XDG_CONFIG_HOME"),
		StateHome:  os.Getenv(daemonStateEnv),
		Label:      "dev.sbxr.ensure." + filepath.Base(os.Getenv(daemonHomeEnv)),
		Environment: map[string]string{
			daemonHomeEnv:  os.Getenv(daemonHomeEnv),
			daemonStateEnv: os.Getenv(daemonStateEnv),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := manager.Uninstall(ctx); err != nil {
			t.Error(err)
		}
	})

	if err := manager.Install(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := manager.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}

	if _, err := ensureDaemon(t.Context(), store, manager); err != nil {
		t.Fatal(err)
	}

	before, err := manager.Status(t.Context())
	if err != nil || !before.Running {
		t.Fatalf("started unit: %+v %v", before, err)
	}

	if _, err := ensureDaemon(t.Context(), store, manager); err != nil {
		t.Fatal(err)
	}

	after, err := manager.Status(t.Context())
	if err != nil || after.PID != before.PID {
		t.Fatalf("reachable daemon restarted: %+v -> %+v: %v", before, after, err)
	}
}

func TestDaemonStartReplyFailure(t *testing.T) {
	for _, mode := range []string{"timeout", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			store := daemonTestStore(t)

			var posts atomic.Int32

			daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Sbxr-Version", "test")

				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `[]`)
					return
				}

				posts.Add(1)
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				_ = http.NewResponseController(w).Flush()

				if mode == "timeout" {
					<-r.Context().Done()
					return
				}

				_, _ = io.WriteString(w, `{"status":`)
			})

			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()

			command := lifecycleCommands()[0]
			command.SetContext(ctx)
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)

			err := command.RunE(command, []string{daemonTestVM})
			if !errors.Is(err, daemon.ErrAmbiguous) || !strings.Contains(err.Error(), "sbxr vm ls") ||
				posts.Load() != 1 {
				t.Fatalf("%s reply: %v, POSTs=%d", mode, err, posts.Load())
			}
		})
	}
}

func TestDaemonStartIgnoresSlowInventory(t *testing.T) {
	store := upgradeCLI(t)

	var posts atomic.Int32

	daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sbxr-Version", "0.2.1")

		if r.URL.Path == "/v1/vms" {
			<-r.Context().Done()
			return
		}

		if r.Method == http.MethodPost {
			posts.Add(1)

			_, _ = io.WriteString(w, `{"status":{"state":"running"}}`)

			return
		}

		_, _ = io.WriteString(w, `{}`)
	})

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	command := lifecycleCommands()[0]
	command.SetContext(ctx)

	err := command.RunE(command, []string{daemonTestVM})
	if err != nil || posts.Load() != 1 {
		t.Fatalf("start behind slow inventory: %v, POSTs=%d", err, posts.Load())
	}
}

func TestDaemonListAllowsSlowInventory(t *testing.T) {
	store := daemonTestStore(t)
	daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(10100 * time.Millisecond):
			w.Header().Set("X-Sbxr-Version", "test")
			_, _ = io.WriteString(w, `[{"name":"slow","state":"unknown","error":"control timeout"}]`)
		case <-r.Context().Done():
		}
	})

	entries, err := listVMs(t.Context(), store)
	if err != nil || len(entries) != 1 || entries[0].Name != "slow" {
		t.Fatalf("slow inventory: %+v %v", entries, err)
	}
}

func TestListVMsFallsBackForLargeResponse(t *testing.T) {
	store := daemonTestStore(t)
	createTestVM(t, store)
	daemonTestServer(t, store, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Sbxr-Version", buildVersion())
		_, _ = io.WriteString(w, "[]"+strings.Repeat(" ", 1<<20))
	})

	entries, err := listVMs(t.Context(), store)
	if err != nil || len(entries) != 1 || entries[0].Name != daemonTestVM {
		t.Fatalf("local inventory count=%d error=%v", len(entries), err)
	}
}
