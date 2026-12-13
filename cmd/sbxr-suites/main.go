// Command sbxr-suites selects acceptance tests and checks go test -json evidence.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

const (
	linux  = "linux"
	module = "github.com/albertsko/sbxr/"
	e2e    = module + "e2e"
	vm     = module + "internal/host/vm"
	proxy  = module + "internal/host/httpsproxy"
	backup = module + "internal/host/backup"
)

type test struct {
	pkg, name string
}

func suites(platform string) map[string][]test {
	groups := map[string][]test{
		"vm": {
			{e2e, "TestCommandStream"},
			{e2e, "TestConcurrentExec"},
			{e2e, "TestForceRestartIsolation"},
			{e2e, "TestGuestRepair"},
			{e2e, "TestOfflineBoot"},
			{e2e, "TestOwnerCrashRecovery"},
			{e2e, "TestRunningVMLock"},
			{e2e, "TestSSHRelay"},
			{vm, "TestBootRejectsCommandLineInjection"},
			{vm, "TestDiskExcludesSecondOwner"},
			{vm, "TestLibkrunConfiguration"},
			{vm, "TestPlatform"},
			{vm, "TestResourceLimits"},
		},
		"daemon": {
			{e2e, "TestDaemonRecoveryPreservesOwner"},
			{e2e, "TestDaemonShutdown"},
			{e2e, "TestDaemonUpgradePreservesOwner"},
			{e2e, "TestLoginUsesOnlyAppliedSettings"},
		},
		"docker": {
			{e2e, "TestDockerRelay"},
			{e2e, "TestDockerService"},
			{e2e, "TestQuickstart"},
			{e2e, "TestRehearsalRegistry"},
		},
		"credentials": {
			{e2e, "TestCredentialBootCA"},
			{e2e, "TestCredentialScope"},
			{proxy, "TestCredentialRedirects"},
			{proxy, "TestHTTPS"},
		},
		"network": {
			{e2e, "TestNetworkPublishedPortsWithoutEgress"},
			{vm, "TestNetworkOwnershipOnBootFailure"},
		},
		"backup": {
			{backup, "TestExclusiveDestinations"},
			{backup, "TestFailedTransfers"},
			{backup, "TestRoundTrip"},
			{backup, "TestUntrustedBackup"},
		},
	}

	if platform == linux {
		groups["vm"] = append(groups["vm"], test{e2e, "TestOwnerSIGTERM"})
	}

	return groups
}

func selectTests(suite, platform string) ([]test, error) {
	groups := suites(platform)

	switch suite {
	case "upgrade":
		return []test{{e2e, "TestDaemonUpgradePreservesOwner"}}, nil
	case "full":
		var all []test
		for _, name := range []string{"vm", "daemon", "docker", "credentials", "network", "backup"} {
			all = append(all, groups[name]...)
		}

		return all, nil
	case "smoke":
		smoke := []test{{e2e, "TestRunningVMLock"}, {e2e, "TestOfflineBoot"}, {vm, "TestLibkrunConfiguration"}}
		if platform == linux {
			smoke = append(smoke, test{e2e, "TestOwnerSIGTERM"})
		}

		return smoke, nil
	}

	tests, ok := groups[suite]
	if !ok {
		return nil, fmt.Errorf("unknown suite %q", suite)
	}

	return tests, nil
}

func pattern(tests []test) string {
	names := make([]string, len(tests))
	for i, entry := range tests {
		names[i] = entry.name
	}

	return "^(" + strings.Join(names, "|") + ")$"
}

func verify(r io.Reader, tests []test) error {
	pending := make(map[test]bool, len(tests))
	for _, entry := range tests {
		pending[entry] = true
	}

	lines := bufio.NewScanner(r)
	for lines.Scan() {
		var event struct {
			Action, Package, Test string
		}

		if err := json.Unmarshal(lines.Bytes(), &event); err != nil {
			return fmt.Errorf("decode test event: %w", err)
		}

		switch event.Action {
		case "", "skip", "fail", "build-fail":
			return fmt.Errorf("invalid test result %q for %s %s", event.Action, event.Package, event.Test)
		case "pass":
			// A matrix run may repeat package results. Only top-level tests count.
			if event.Test == "" || strings.Contains(event.Test, "/") {
				continue
			}

			entry := test{event.Package, event.Test}
			if !pending[entry] {
				return fmt.Errorf("unexpected or duplicate pass: %s %s", entry.pkg, entry.name)
			}

			delete(pending, entry)
		}
	}

	if err := lines.Err(); err != nil {
		return fmt.Errorf("read test results: %w", err)
	}

	for entry := range pending {
		return fmt.Errorf("missing pass: %s %s", entry.pkg, entry.name)
	}

	return nil
}

func run(args []string) error {
	selecting := len(args) == 2 && args[0] == "select"
	verifying := len(args) == 3 && (args[0] == "verify" || args[0] == "verify-linux" || args[0] == "verify-darwin")

	if !selecting && !verifying {
		return errors.New("usage: sbxr-suites select SUITE | verify[-linux|-darwin] SUITE FILE.jsonl")
	}

	platform := runtime.GOOS
	if verifying && args[0] != "verify" {
		platform = strings.TrimPrefix(args[0], "verify-")
	}

	tests, err := selectTests(args[1], platform)
	if err != nil {
		return err
	}

	if selecting {
		fmt.Println(pattern(tests))

		return nil
	}

	file, err := os.Open(args[2]) // #nosec G703 -- The caller chooses the local evidence file.
	if err != nil {
		return fmt.Errorf("open test results: %w", err)
	}

	return errors.Join(verify(file, tests), file.Close())
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
