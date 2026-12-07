package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/unit"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/spf13/cobra"
)

const (
	checkOK      = "ok"
	checkWarning = "warning"
	checkError   = "error"

	checkVirtualization = "virtualization"
	checkDaemon         = "daemon"
)

type doctorCheck struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail"`
	Hint   string `json:"hint"`
}

type doctorReport struct {
	CLIVersion string        `json:"cli_version"`
	Checks     []doctorCheck `json:"checks"`
}

// doctorProbes reads host state. Each probe fails independently of the others.
type doctorProbes struct {
	store     func() (vmstore.Store, error)
	platform  func(context.Context) []doctorCheck
	payload   func() error
	unit      func(context.Context) (unit.Status, error)
	daemon    func(context.Context, vmstore.Store) (string, error)
	inventory func(context.Context, vmstore.Store) ([]daemon.Entry, error)
	dns       func(context.Context, vm.DNS) (network.DNSState, error)
}

func doctorCommand() *cobra.Command { return newDoctorCommand(systemDoctorProbes()) }

func newDoctorCommand(probes doctorProbes) *cobra.Command {
	var asJSON bool

	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{
		Use:   "doctor",
		Short: "Report virtualization, lifecycle and DNS health",
		Args:  cobra.NoArgs,
	}
	command.Flags().BoolVar(&asJSON, "json", false, "Print a JSON object")
	command.RunE = func(command *cobra.Command, _ []string) error {
		return runDoctor(command.Context(), command.OutOrStdout(), probes, asJSON)
	}

	return command
}

func systemDoctorProbes() doctorProbes {
	return doctorProbes{
		store:    commandStore,
		platform: platformChecks,
		payload: func() error {
			executable, err := os.Executable()
			if err != nil {
				return fmt.Errorf("locate executable: %w", err)
			}

			return checkPayload(executable)
		},
		unit: func(ctx context.Context) (unit.Status, error) {
			manager, _, err := daemonUnit()
			if err != nil {
				return unit.Status{}, err
			}

			return manager.Status(ctx)
		},
		daemon: func(ctx context.Context, store vmstore.Store) (string, error) {
			return daemon.Client{Run: store.Run}.Observe(ctx)
		},
		inventory: daemon.List,
		dns:       network.ProbeDNS,
	}
}

// runDoctor prints the complete report before it reports failure through the exit status.
func runDoctor(ctx context.Context, output io.Writer, probes doctorProbes, asJSON bool) error {
	report := diagnose(ctx, probes)
	if failure, ok := ctx.Value(upgradeFailureKey{}).(*upgradeFailure); ok {
		if probe, ok := errors.AsType[*daemon.UpgradeProbeError](failure.err); ok {
			detail := strings.ReplaceAll(probe.Err.Error(), "\n", "; ")
			for _, check := range report.Checks {
				if check.Name == checkDaemon && check.State == checkError && detail == check.Detail {
					failure.reported = true
				}
			}
		}
	}

	if err := writeDoctorReport(output, report, asJSON); err != nil {
		return fmt.Errorf("write doctor report: %w", err)
	}

	for _, check := range report.Checks {
		if check.State == checkError {
			return commandExitError(1)
		}
	}

	return nil
}

func writeDoctorReport(output io.Writer, report doctorReport, asJSON bool) error {
	if asJSON {
		if err := json.MarshalWrite(output, report); err != nil {
			return err //nolint:wrapcheck // runDoctor wraps write failures once.
		}

		_, err := fmt.Fprintln(output)

		return err //nolint:wrapcheck // runDoctor wraps write failures once.
	}

	lines := []string{"cli_version: " + report.CLIVersion}
	for _, check := range report.Checks {
		lines = append(lines, check.Name+": "+check.State+": "+check.Detail)
		if check.Hint != "" {
			lines = append(lines, check.Name+": hint: "+check.Hint)
		}
	}

	_, err := fmt.Fprintln(output, strings.Join(lines, "\n"))

	return err //nolint:wrapcheck // runDoctor wraps write failures once.
}

// diagnose runs independent checks concurrently under one overall deadline.
func diagnose(ctx context.Context, probes doctorProbes) doctorReport {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	store, storeErr := probes.store()
	groups := []func() []doctorCheck{
		func() []doctorCheck { return probes.platform(ctx) },
		func() []doctorCheck { return []doctorCheck{payloadCheck(probes.payload())} },
		func() []doctorCheck { return []doctorCheck{unitCheck(probes.unit(ctx))} },
		func() []doctorCheck {
			if storeErr != nil {
				return []doctorCheck{newCheck(checkDaemon, checkError, storeErr.Error(), "")}
			}

			return []doctorCheck{daemonCheck(probes.daemon(ctx, store))}
		},
		func() []doctorCheck {
			if storeErr != nil {
				return []doctorCheck{newCheck("socket_paths", checkError, storeErr.Error(), "")}
			}

			return []doctorCheck{socketPathsCheck(store)}
		},
		func() []doctorCheck {
			if storeErr != nil {
				return []doctorCheck{newCheck("vm_hosts", checkError, storeErr.Error(), "")}
			}

			entries, err := probes.inventory(ctx, store)

			return hostChecks(entries, err)
		},
		func() []doctorCheck {
			state, err := probes.dns(ctx, vm.DNS{Mode: "auto", PrivateDomains: []string{}})
			return dnsChecks(state, err)
		},
	}
	results := make([][]doctorCheck, len(groups))

	var workers sync.WaitGroup
	for index, check := range groups {
		workers.Go(func() { results[index] = check() })
	}

	workers.Wait()

	report := doctorReport{CLIVersion: buildVersion(), Checks: []doctorCheck{}}
	for _, checks := range results {
		report.Checks = append(report.Checks, checks...)
	}

	return report
}

// newCheck keeps each detail on one text line, since joined errors contain newlines.
func newCheck(name, state, detail, hint string) doctorCheck {
	return doctorCheck{Name: name, State: state, Detail: strings.ReplaceAll(detail, "\n", "; "), Hint: hint}
}

// checkPayload verifies the VM payload that vm start loads beside the executable.
func checkPayload(executable string) error {
	directory := filepath.Join(filepath.Dir(executable), "libexec", "sbxr")

	var missing []error

	for _, name := range []string{libkrunFilename, "kernel", "initramfs.cpio"} {
		info, err := os.Stat(filepath.Join(directory, name))
		if err == nil && !info.Mode().IsRegular() {
			err = errors.New("not a regular file")
		}

		if err != nil {
			missing = append(missing, fmt.Errorf("%s: %w", name, err))
		}
	}

	return errors.Join(missing...)
}

func payloadCheck(err error) doctorCheck {
	if err != nil {
		return newCheck("payload", checkError, err.Error(),
			"Reinstall sbxr so libexec/sbxr sits beside the executable")
	}

	return newCheck("payload", checkOK, "libkrun, kernel and initramfs are present", "")
}

func unitCheck(status unit.Status, err error) doctorCheck {
	switch {
	case err != nil:
		return newCheck("unit", checkError, err.Error(), "")
	case !status.Installed:
		return newCheck("unit", checkWarning, "daemon unit is not installed", "Run sbxr daemon install")
	default:
		detail := fmt.Sprintf("installed, loaded %t, running %t, pid %d", status.Loaded, status.Running, status.PID)
		return newCheck("unit", checkOK, detail, "")
	}
}

func daemonCheck(version string, err error) doctorCheck {
	cli := buildVersion()

	switch {
	case daemon.Unavailable(err):
		return newCheck(checkDaemon, checkWarning, "daemon is not running; sbxr vm start starts it", "")
	case err != nil:
		hint := ""
		if strings.Contains(err.Error(), "malformed HTTP") || strings.Contains(err.Error(), "missing version header") {
			hint = "An older sbxr daemon is running; run sbxr daemon install from this version"
		}

		return newCheck(checkDaemon, checkError, err.Error(), hint)
	case version != cli:
		return newCheck(checkDaemon, checkWarning, fmt.Sprintf("daemon %s differs from CLI %s", version, cli), "")
	default:
		return newCheck(checkDaemon, checkOK, "daemon "+version+" matches the CLI", "")
	}
}

func socketPathsCheck(store vmstore.Store) doctorCheck {
	names, err := store.Names()
	if err != nil {
		return newCheck("socket_paths", checkError, err.Error(), "")
	}

	sockets := []string{filepath.Join(store.Run, "daemon.sock")}

	for _, name := range names {
		for _, socket := range []string{"ctl.sock", "docker.sock", "agent.sock"} {
			sockets = append(sockets, filepath.Join(store.Run, "vms", name, socket))
		}
	}

	var failures []string

	for _, socket := range sockets {
		if err := paths.CheckSocketPath(socket); err != nil {
			failures = append(failures, socket+": "+err.Error())
		}
	}

	if len(failures) != 0 {
		return newCheck("socket_paths", checkError, strings.Join(failures, "; "), "")
	}

	detail := fmt.Sprintf("all %d socket paths fit the platform limit", len(sockets))

	return newCheck("socket_paths", checkOK, detail, "")
}

// hostChecks reports host versions and the live DNS state that each running VM host serves.
func hostChecks(entries []daemon.Entry, err error) []doctorCheck {
	if err != nil {
		return []doctorCheck{newCheck("vm_hosts", checkError, err.Error(), "")}
	}

	var (
		problems []string
		dns      []doctorCheck
	)

	running := 0
	versionMismatch := false
	cli := buildVersion()

	for _, entry := range entries {
		if entry.State != "unknown" && entry.Error != "" {
			problems = append(problems, entry.Name+": "+entry.Error)
		}

		switch {
		case entry.State == "unknown":
			problems = append(problems, entry.Name+" unreachable: "+entry.Error)
		case entry.State == "stopped":
			continue
		case entry.Version != cli:
			problems = append(problems, entry.Name+" "+entry.Version)
			versionMismatch = true
		}

		if entry.State != "running" {
			continue
		}

		running++

		if entry.DNS == nil {
			dns = append(dns, newCheck("dns:"+entry.Name, checkWarning,
				"host "+entry.Version+" reports no DNS diagnostics; stop and exec remain usable",
				"Restart the VM to run it with the current host"))

			continue
		}

		state := checkOK
		if entry.DNS.DiscoveryError != "" {
			state = checkWarning
		}

		dns = append(dns, newCheck("dns:"+entry.Name, state, describeDNS(*entry.DNS), ""))
	}

	summary := fmt.Sprintf("%d VMs, %d running", len(entries), running)
	hosts := newCheck("vm_hosts", checkOK, summary, "")

	if len(problems) != 0 {
		hint := ""
		if versionMismatch {
			hint = "A running VM keeps its host version until it restarts"
		}

		hosts = newCheck("vm_hosts", checkWarning, summary+"; CLI "+cli+"; "+strings.Join(problems, "; "), hint)
	}

	return append([]doctorCheck{hosts}, dns...)
}

func dnsChecks(state network.DNSState, probeErr error) []doctorCheck {
	discovery := newCheck("dns", checkOK, describeDNS(state), "")
	if state.DiscoveryError != "" {
		discovery.State = checkWarning
		discovery.Hint = "Until discovery succeeds, guests send all names to host DNS without Cloudflare filtering"
	}

	if probeErr == nil {
		return []doctorCheck{discovery, newCheck("doh", checkOK, "Cloudflare DoH answered example.com", "")}
	}

	const hint = "Cloudflare DoH failures return SERVFAIL without fallback. " +
		"Allow security.cloudflare-dns.com, or set dns.mode: host in vm.json to use host DNS without filtering"

	if state.PublicResolver == "host" {
		detail := probeErr.Error() + "; current routing sends public names to host DNS"
		return []doctorCheck{discovery, newCheck("doh", checkWarning, detail, hint)}
	}

	detail := probeErr.Error() + "; guests get SERVFAIL for public names"

	return []doctorCheck{discovery, newCheck("doh", checkError, detail, hint)}
}

func describeDNS(state network.DNSState) string {
	list := func(domains []string) string {
		if len(domains) == 0 {
			return "none"
		}

		return strings.Join(domains, ",")
	}

	detail := fmt.Sprintf(
		"mode %s, public resolver %s, VPN default %t, split %s, search %s, private %s",
		state.Mode, state.PublicResolver, state.VPNDefault,
		list(state.SplitDomains), list(state.SearchDomains), list(state.PrivateDomains),
	)
	if state.DiscoveryError != "" {
		detail += ", discovery error: " + state.DiscoveryError
	}

	return detail
}
