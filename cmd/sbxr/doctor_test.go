package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/unit"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	doctorCloudflare = "cloudflare"
	doctorHost       = "host"
	doctorDoH        = "doh"
	doctorDNS        = "dns"
	doctorRunning    = "running"
	doctorAuto       = "auto"
)

// healthyDoctorProbes reports a working host with one current running VM.
func healthyDoctorProbes(t *testing.T) doctorProbes {
	t.Helper()

	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortTempDir(t)}
	createTestVM(t, store)

	return doctorProbes{
		store: func() (vmstore.Store, error) { return store, nil },
		platform: func(context.Context) []doctorCheck {
			return []doctorCheck{{Name: checkVirtualization, State: checkOK, Detail: "available", Hint: ""}}
		},
		payload: func() error { return nil },
		unit: func(context.Context) (unit.Status, error) {
			return unit.Status{Installed: true, Loaded: true, Running: true, PID: 7}, nil
		},
		daemon: func(context.Context, vmstore.Store) (string, error) { return buildVersion(), nil },
		inventory: func(context.Context, vmstore.Store) ([]daemon.Entry, error) {
			return []daemon.Entry{{
				Name: daemonTestVM, State: doctorRunning, Workload: "none",
				Version: buildVersion(), Ports: []string{},
				DNS: &network.DNSState{Mode: doctorAuto, PublicResolver: doctorCloudflare},
			}}, nil
		},
		dns: func(context.Context, vm.DNS) (network.DNSState, error) {
			return network.DNSState{Mode: doctorAuto, PublicResolver: doctorCloudflare}, nil
		},
	}
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	//nolint:usetesting // macOS Unix sockets require a short path.
	dir, err := os.MkdirTemp("/tmp", "sx-doc-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}

func doctorJSON(t *testing.T, probes doctorProbes) (doctorReport, error) {
	t.Helper()

	var output bytes.Buffer

	err := runDoctor(t.Context(), &output, probes, true)

	var report doctorReport
	if decodeErr := json.Unmarshal(output.Bytes(), &report); decodeErr != nil {
		t.Fatalf("decode report %q: %v", output.String(), decodeErr)
	}

	return report, err
}

func findCheck(t *testing.T, report doctorReport, name string) doctorCheck {
	t.Helper()

	for _, check := range report.Checks {
		if check.Name == name {
			return check
		}
	}

	t.Fatalf("report lacks check %q: %+v", name, report.Checks)

	return doctorCheck{}
}

func wantState(t *testing.T, report doctorReport, name, state string) doctorCheck {
	t.Helper()

	check := findCheck(t, report, name)
	if check.State != state {
		t.Fatalf("%s = %+v, want state %s", name, check, state)
	}

	return check
}

func TestDoctorReportsIndependentFailures(t *testing.T) {
	t.Parallel()

	probes := healthyDoctorProbes(t)
	store, _ := probes.store()
	// The VM exists, but this runtime directory leaves no room for its socket names.
	store.Run = "/tmp/" + strings.Repeat("r", 120)
	probes.store = func() (vmstore.Store, error) { return store, nil }
	probes.platform = func(context.Context) []doctorCheck {
		return []doctorCheck{{Name: checkVirtualization, State: checkError, Detail: "kern.hv_support=0", Hint: ""}}
	}
	probes.payload = func() error { return errors.New("find kernel: no such file") }
	probes.unit = func(context.Context) (unit.Status, error) { return unit.Status{}, errors.New("launchctl hung") }
	probes.daemon = func(context.Context, vmstore.Store) (string, error) {
		return "", errors.New("daemon socket: permission denied")
	}
	probes.inventory = func(context.Context, vmstore.Store) ([]daemon.Entry, error) {
		return []daemon.Entry{
			{Name: "older", State: doctorRunning, Version: "0.1.9"},
			{
				Name: "current", State: doctorRunning, Version: buildVersion(),
				DNS: &network.DNSState{PublicResolver: doctorHost, DiscoveryError: "discovery unavailable"},
			},
			{Name: "hung", State: "unknown", Error: "VM status: context deadline exceeded"},
		}, nil
	}
	probes.dns = func(context.Context, vm.DNS) (network.DNSState, error) {
		return network.DNSState{PublicResolver: doctorCloudflare}, errors.New("probe DoH: connection refused")
	}

	report, err := doctorJSON(t, probes)
	if code, ok := errors.AsType[commandExitError](err); !ok || code != 1 {
		t.Fatalf("doctor error = %v, want exit status 1", err)
	}

	if report.CLIVersion != buildVersion() {
		t.Fatalf("cli_version = %q", report.CLIVersion)
	}

	for name, state := range map[string]string{
		checkVirtualization: checkError, "payload": checkError, "unit": checkError, "daemon": checkError,
		"socket_paths": checkError, "vm_hosts": checkWarning, "dns:older": checkWarning, "dns:current": checkWarning,
		doctorDNS: checkOK, doctorDoH: checkError,
	} {
		wantState(t, report, name, state)
	}

	if hosts := findCheck(t, report, "vm_hosts"); !strings.Contains(hosts.Detail, "older 0.1.9") ||
		!strings.Contains(hosts.Detail, "hung") {
		t.Fatalf("vm_hosts hides a host: %+v", hosts)
	}

	if socket := findCheck(t, report, "socket_paths"); !strings.Contains(socket.Detail, "ctl.sock") {
		t.Fatalf("socket_paths = %+v", socket)
	}

	var text bytes.Buffer
	if err := runDoctor(t.Context(), &text, probes, false); err == nil {
		t.Fatal("text report succeeded with errors")
	}

	for _, check := range report.Checks {
		if !strings.Contains(text.String(), check.Name+": "+check.State+": ") {
			t.Fatalf("text report lacks %s line:\n%s", check.Name, text.String())
		}
	}
}

func TestDoctorHealthyAndMissingUnit(t *testing.T) {
	t.Parallel()

	report, err := doctorJSON(t, healthyDoctorProbes(t))
	if err != nil {
		t.Fatalf("healthy doctor failed: %v", err)
	}

	for _, check := range report.Checks {
		if check.State != checkOK {
			t.Fatalf("healthy check = %+v", check)
		}
	}

	probes := healthyDoctorProbes(t)
	probes.unit = func(context.Context) (unit.Status, error) { return unit.Status{}, nil }
	probes.daemon = func(context.Context, vmstore.Store) (string, error) { return "", os.ErrNotExist }

	report, err = doctorJSON(t, probes)
	if err != nil {
		t.Fatalf("missing unit is an error: %v", err)
	}

	if check := wantState(t, report, "unit", checkWarning); !strings.Contains(check.Hint, "sbxr daemon install") {
		t.Fatalf("unit hint = %q", check.Hint)
	}

	wantState(t, report, "daemon", checkWarning)

	probes = healthyDoctorProbes(t)
	probes.daemon = func(context.Context, vmstore.Store) (string, error) { return "0.1.9", nil }

	report, _ = doctorJSON(t, probes)
	if check := wantState(t, report, "daemon", checkWarning); !strings.Contains(check.Detail, "0.1.9") {
		t.Fatalf("daemon version mismatch = %+v", check)
	}
}

func TestDoctorDoHFailure(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, resolver, discovery, doh, dns string
		failed                              bool
	}{
		{name: "public route", resolver: doctorCloudflare, failed: true, doh: checkError, dns: checkOK},
		{name: "split probe domain", resolver: doctorCloudflare, failed: true, doh: checkError, dns: checkOK},
		{name: "host route", resolver: doctorHost, failed: true, doh: checkWarning, dns: checkOK},
		{
			name: "discovery failure", resolver: doctorHost, discovery: "discovery unavailable: closed",
			failed: true, doh: checkWarning, dns: checkWarning,
		},
		{name: "reachable", resolver: doctorCloudflare, doh: checkOK, dns: checkOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			probes := healthyDoctorProbes(t)
			probes.dns = func(_ context.Context, config vm.DNS) (network.DNSState, error) {
				if config.Mode != doctorAuto {
					t.Errorf("probe mode = %q, want the default auto policy", config.Mode)
				}

				state := network.DNSState{
					Mode:           doctorAuto,
					PublicResolver: test.resolver,
					DiscoveryError: test.discovery,
				}
				if test.name == "split probe domain" {
					state.SplitDomains = []string{"example.com."}
				}

				if test.failed {
					return state, errors.New("probe DoH: exchange DoH: i/o timeout")
				}

				return state, nil
			}

			report, err := doctorJSON(t, probes)
			if (err != nil) != (test.doh == checkError) {
				t.Fatalf("doctor error = %v, DoH state %s", err, test.doh)
			}

			failedDoH := wantState(t, report, doctorDoH, test.doh)
			wantState(t, report, doctorDNS, test.dns)

			if !test.failed {
				return
			}

			if !strings.Contains(failedDoH.Hint, "dns.mode: host") ||
				!strings.Contains(failedDoH.Detail, "i/o timeout") {
				t.Fatalf("DoH failure = %+v", failedDoH)
			}

			if dnsCheck := findCheck(t, report, doctorDNS); test.discovery != "" &&
				!strings.Contains(dnsCheck.Detail, "closed") {
				t.Fatalf("discovery detail lost: %+v", dnsCheck)
			}
		})
	}
}

func TestDoctorPayloadCheck(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	executable := filepath.Join(root, "sbxr")
	payload := filepath.Join(root, "libexec", "sbxr")

	if err := os.MkdirAll(filepath.Join(payload, "kernel"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(payload, libkrunFilename), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	check := payloadCheck(checkPayload(executable))
	if check.State != checkError || !strings.Contains(check.Detail, "kernel: not a regular file; initramfs.cpio: ") ||
		strings.Contains(check.Detail, libkrunFilename) {
		t.Fatalf("incomplete payload = %+v", check)
	}

	if err := os.Remove(filepath.Join(payload, "kernel")); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"kernel", "initramfs.cpio"} {
		if err := os.WriteFile(filepath.Join(payload, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if check := payloadCheck(checkPayload(executable)); check.State != checkOK {
		t.Fatalf("complete payload = %+v", check)
	}
}
