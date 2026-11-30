package e2e

import (
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func runOwnedLedger(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost
	stop := func() {
		e2eSuite.cli(t, "host", "stop", host, "--json")

		if status := idleStatus(t); status.Host.Idle.Phase != offSample || len(status.Host.Processes) != 0 {
			t.Fatal("VM-off ledger requires an off host without workers")
		}
	}
	capture := func(label string) time.Time {
		at := time.Now()
		used, raw := physicalMemoryUsed(t)
		t.Logf("ledger %s %s gate_used=%d\n%s", label, at.UTC(), used, raw)

		script := filepath.Join(e2eSuite.repoRoot, "tasks", "measure", "owned-ledger.py")

		cmd := exec.CommandContext(t.Context(), "uv", "run", "--offline", "--no-project", script, e2eSuite.binary, e2eSuite.artifactDir, label)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("capture %s: %v: %s", label, err, output)
		}

		return at
	}

	stop()

	start := capture(offSample)

	e2eSuite.docker(t, host, "info", "--format", "{{.ServerVersion}}")

	ready := capture("ready")

	waitForMeasurementIdle(t)

	strict := capture("strict-idle")

	time.Sleep(30 * time.Second)
	waitForMeasurementIdle(t)

	later := capture("later-idle")

	stop()

	control := capture("control-off")

	for _, phase := range []struct {
		label string
		at    time.Time
	}{{"control-ready", ready}, {"control-strict", strict}, {"control-later", later}} {
		time.Sleep(time.Until(control.Add(phase.at.Sub(start))))
		capture(phase.label)
	}
}
