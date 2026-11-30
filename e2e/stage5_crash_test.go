package e2e

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func testStage5CrashAfterIdle(t *testing.T) {
	t.Helper()

	const stage5Stopped = "stopped"

	host := e2eSuite.primaryHost + "-c"
	e2eSuite.hosts = append(e2eSuite.hosts, host)
	e2eSuite.writeHostConfig(t, host)
	path := hostConfigPath(host)

	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	content := bytes.Replace(original, []byte("idle_timeout: 1h"), []byte("idle_timeout: 3s\nca_key_store: file"), 1)
	if err := writeAtomicTestFile(path, content); err != nil {
		t.Fatal(err)
	}

	e2eSuite.cli(t, "host", "create", host, "--yes", "--json")
	e2eSuite.docker(t, host, "pull", e2eSuite.images[busyboxRepository])
	boot := guestBootID(t, host)
	status := func() stage5Status {
		result := e2eSuite.cli(t, "host", "status", host, "--json")

		var observation stage5Status
		if err := json.Unmarshal([]byte(result.stdout), &observation); err != nil {
			t.Fatal(err)
		}

		return observation
	}

	deadline := time.Now().Add(time.Minute)
	for status().Host.State != stage5Stopped {
		if time.Now().After(deadline) {
			t.Fatal("fresh crash fixture never idle-stopped")
		}

		time.Sleep(200 * time.Millisecond)
	}

	// This boundary is durable: intent and actual process exit must already agree.
	statePath := filepath.Join(environmentValue(e2eSuite.env, "XDG_STATE_HOME"), "sbxr", "hosts", host, "vm.json")

	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	var durable struct {
		DesiredRunning *bool `json:"desired_running"`
		Processes      []struct {
			PID int `json:"pid"`
		} `json:"processes"`
	}
	if err := json.Unmarshal(data, &durable); err != nil {
		t.Fatal(err)
	}

	if durable.DesiredRunning == nil || *durable.DesiredRunning || len(durable.Processes) != 0 {
		t.Fatal("cannot inject daemon crash before durable off and recorded process exit agree")
	}

	daemon := isolatedDaemon(t)
	if err := daemon.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}

	waitForStage5Restart(t, daemon.Pid)

	for until := time.Now().Add(2 * shortIdle); time.Now().Before(until); {
		current := status()
		if current.Host.State != stage5Stopped || len(current.Host.Processes) != 0 {
			t.Fatalf("daemon restart resurrected idle-stopped host: %+v", current.Host)
		}

		time.Sleep(100 * time.Millisecond)
	}

	if next := guestBootID(t, host); boot == "" || next == "" || boot == next {
		t.Fatalf("independent Docker demand did not boot a new guest: %q -> %q", boot, next)
	}

	e2eSuite.cli(t, "host", "remove", host, "--yes", "--json")
	e2eSuite.removedHosts[host] = true
}

func waitForStage5Restart(t *testing.T, previous int) {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)
	for {
		result, err := e2eSuite.execute(t.Context(), 3*time.Second, nil, e2eSuite.binary, "daemon", "status", "--json")
		if err == nil {
			var identity struct {
				PID int `json:"pid"`
			}
			if err := json.Unmarshal([]byte(result.stdout), &identity); err != nil {
				t.Fatal(err)
			}

			if identity.PID > 1 && identity.PID != previous {
				return
			}
		}

		if time.Now().After(deadline) {
			t.Fatal("daemon did not recover after SIGKILL")
		}

		time.Sleep(100 * time.Millisecond)
	}
}
