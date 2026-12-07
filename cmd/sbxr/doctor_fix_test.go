//nolint:paralleltest // Cobra integration tests share process environment through daemonTestStore.
package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/unit"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/spf13/cobra"
)

func TestDoctorStoreErrorSingleLine(t *testing.T) {
	probes := healthyDoctorProbes(t)
	probes.store = func() (vmstore.Store, error) { return vmstore.Store{}, errors.New("first\nsecond") }

	report, _ := doctorJSON(t, probes)
	for _, name := range []string{checkDaemon, "socket_paths", "vm_hosts"} {
		if got := findCheck(t, report, name); got.Detail != "first; second" {
			t.Fatalf("check = %+v", got)
		}
	}
}

func TestDoctorHostInventoryError(t *testing.T) {
	checks := hostChecks(
		[]daemon.Entry{{
			Name: "live", State: doctorRunning, Version: buildVersion(), Error: "invalid vm.json",
			DNS: &network.DNSState{Mode: doctorAuto, PublicResolver: doctorCloudflare},
		}},
		nil,
	)
	if checks[0].State != checkWarning || !strings.Contains(checks[0].Detail, "invalid vm.json") || len(checks) != 2 ||
		checks[1].State != checkOK {
		t.Fatalf("host checks = %+v", checks)
	}

	unreachable := hostChecks([]daemon.Entry{{Name: "hung", State: "unknown", Error: "host control timed out"}}, nil)
	if unreachable[0].Hint != "" {
		t.Fatalf("unreachable host has version hint: %+v", unreachable)
	}
}

func TestDoctorConcurrentDeadline(t *testing.T) {
	probes := healthyDoctorProbes(t)
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{}, 4)
		release := make(chan struct{})
		block := func(ctx context.Context) {
			started <- struct{}{}

			select {
			case <-release:
				<-ctx.Done()
			case <-ctx.Done():
				t.Error("probe deadline elapsed before every probe entered")
			}
		}

		go func() {
			for range 4 {
				<-started
			}

			close(release)
		}()

		probes.platform = func(ctx context.Context) []doctorCheck { block(ctx); return nil }
		probes.unit = func(ctx context.Context) (unit.Status, error) { block(ctx); return unit.Status{}, ctx.Err() }
		probes.daemon = func(ctx context.Context, _ vmstore.Store) (string, error) { block(ctx); return "", ctx.Err() }
		probes.inventory = func(ctx context.Context, _ vmstore.Store) ([]daemon.Entry, error) {
			block(ctx)
			return nil, ctx.Err()
		}
		before := time.Now()

		report := diagnose(t.Context(), probes)
		if time.Since(before) > 20*time.Second {
			t.Fatalf("checks took %s: %+v", time.Since(before), report)
		}
	})
}

func TestDoctorMalformedDaemonIndependentInventory(t *testing.T) {
	store := daemonTestStore(t)
	createTestVM(t, store)
	daemonTestServer(t, store, func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()

		_, _ = io.WriteString(conn, "HTTP/1.1 JSON-RPC incompatible\r\n\r\n")
	})

	dir := filepath.Join(store.Run, "vms", daemonTestVM)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, "ctl.sock"))
	if err != nil {
		t.Fatal(err)
	}

	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Sbxr-Version", buildVersion())
		_, _ = io.WriteString(w, `{"state":"running","dns":{"mode":"auto","public_resolver":"cloudflare"}}`)
	})}

	t.Cleanup(func() { _ = server.Close() })

	go func() { _ = server.Serve(listener) }()

	probes := healthyDoctorProbes(t)
	system := systemDoctorProbes()
	probes.store, probes.daemon, probes.inventory = system.store, system.daemon, system.inventory
	report, _ := doctorJSON(t, probes)
	wantState(t, report, "vm_hosts", checkOK)
	wantState(t, report, "dns:"+daemonTestVM, checkOK)

	failed := wantState(t, report, checkDaemon, checkError)
	if !strings.Contains(failed.Hint, "sbxr daemon install") {
		t.Fatalf("daemon hint = %+v", failed)
	}
}

func TestDoctorCommandJSONPreflight(t *testing.T) {
	previousVersion := version
	version = "0.2.1"

	t.Cleanup(func() { version = previousVersion })

	for _, repeated := range []bool{true, false} {
		name := "repeated endpoint error"
		if !repeated {
			name = "different preflight error"
		}

		t.Run(name, func(t *testing.T) {
			store := daemonTestStore(t)

			var requests atomic.Int32

			daemonTestServer(t, store, func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)

				_, _ = io.WriteString(w, "{}")
			})
			probes := healthyDoctorProbes(t)

			probes.store = func() (vmstore.Store, error) { return store, nil }
			if repeated {
				probes.daemon = systemDoctorProbes().daemon
			}

			command := newDoctorCommand(probes)
			root := &cobra.Command{Use: "sbxr [command]", SilenceErrors: true, SilenceUsage: true}
			root.AddCommand(command)
			addUpgradePreflight(root)

			var output, diagnostics strings.Builder
			root.SetOut(&output)
			root.SetErr(&diagnostics)
			root.SetArgs([]string{"doctor", daemonJSONFlag})

			if err := root.ExecuteContext(t.Context()); (err != nil) != repeated {
				t.Fatalf("doctor error = %v", err)
			}

			var report doctorReport
			if err := json.Unmarshal([]byte(output.String()), &report); err != nil {
				t.Fatalf("stdout is not JSON: %v", err)
			}

			wantRequests := int32(1)
			wantDaemon := checkOK

			if repeated {
				wantRequests = 2
				wantDaemon = checkError
			}

			wantState(t, report, checkDaemon, wantDaemon)

			if requests.Load() != wantRequests {
				t.Fatalf("preflight plus doctor made %d requests, want %d", requests.Load(), wantRequests)
			}

			if repeated && diagnostics.Len() != 0 {
				t.Fatalf("duplicate preflight diagnostic: %s", &diagnostics)
			}

			if !repeated && !strings.Contains(diagnostics.String(), "sbxr: daemon upgrade:") {
				t.Fatalf("missing distinct preflight diagnostic: %s", &diagnostics)
			}
		})
	}
}

func TestDoctorReportsDetachErrorMatchingStatusDetail(t *testing.T) {
	store := upgradeCLI(t)
	daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sbxr-Version", "0.2.0")

		if r.Method == http.MethodPost {
			http.Error(w, "same failure", http.StatusInternalServerError)
			return
		}
	})
	probes := healthyDoctorProbes(t)
	probes.daemon = func(context.Context, vmstore.Store) (string, error) { return "", errors.New("same failure") }
	command := newDoctorCommand(probes)
	root := &cobra.Command{Use: "sbxr [command]", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(command)
	addUpgradePreflight(root)

	var diagnostics strings.Builder

	root.SetOut(io.Discard)
	root.SetErr(&diagnostics)
	root.SetArgs([]string{"doctor"})

	_ = root.ExecuteContext(t.Context())
	if !strings.Contains(diagnostics.String(), "detach daemon") {
		t.Fatalf("missing distinct detach failure: %s", &diagnostics)
	}
}
