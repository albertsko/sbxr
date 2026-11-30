package e2e

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const wakeSpawned = "wake_spawned"

func testStage5CrashBoundaries(t *testing.T) {
	t.Helper()
	requireResumeBuild(t)
	e2eSuite.cli(t, "host", "stop", e2eSuite.primaryHost, "--json")

	for index, boundary := range []string{"stop_persisted", "stop_requested", wakeSpawned} {
		if !t.Run(boundary, func(t *testing.T) {
			stage5BoundaryCrash(t, boundary, fmt.Sprintf("%s-b%d", e2eSuite.primaryHost, index))
		}) {
			t.FailNow()
		}
	}
}

func stage5BoundaryCrash(t *testing.T, boundary, host string) {
	t.Helper()

	e2eSuite.hosts = append(e2eSuite.hosts, host)
	e2eSuite.writeHostConfig(t, host)
	path := hostConfigPath(host)

	initial, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	initial = append(initial, []byte("ca_key_store: file\n")...)
	if err := writeAtomicTestFile(path, initial); err != nil {
		t.Fatal(err)
	}

	e2eSuite.cli(t, "host", "create", host, "--yes", "--json")
	e2eSuite.docker(t, host, "pull", e2eSuite.images[busyboxRepository])

	originalBoot := guestBootID(t, host)
	if !bootPattern.MatchString(originalBoot) {
		t.Fatalf("invalid initial boot ID %q", originalBoot)
	}

	out := e2eSuite.run(t, "docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}", "sbxr-"+host).stdout

	endpoint, err := url.Parse(strings.TrimSpace(out))
	if err != nil || endpoint.Scheme != "unix" || !filepath.IsAbs(endpoint.Path) {
		t.Fatalf("invalid isolated Docker context %q", out)
	}

	runtimeRoot := filepath.Dir(filepath.Dir(filepath.Dir(endpoint.Path)))

	workerCommand := e2eSuite.binary + " __vm " + filepath.Join(runtimeRoot, "vms", host, "vm-config.json")
	if boundary == wakeSpawned {
		e2eSuite.cli(t, "host", "stop", host, "--json")
	}

	daemon := isolatedDaemon(t)
	hostDir := filepath.Join(environmentValue(e2eSuite.env, "XDG_STATE_HOME"), "sbxr", "hosts", host)

	reached := armStage5Boundary(t, hostDir, boundary, daemon)
	if boundary == wakeSpawned {
		// A silent accepted connection is Docker demand even if it never writes a request.
		var dialer net.Dialer

		conn, err := dialer.DialContext(t.Context(), "unix", endpoint.Path)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	} else {
		short := bytes.Replace(initial, []byte("idle_timeout: 1h"), []byte("idle_timeout: 3s"), 1)
		if bytes.Equal(initial, short) {
			t.Fatal("missing fixture idle timeout")
		}

		if err := writeAtomicTestFile(path, short); err != nil {
			t.Fatal(err)
		}
	}

	deadline := time.Now().Add(time.Minute)
	for !boundaryReached(t, reached) {
		if time.Now().After(deadline) {
			t.Fatalf("tagged daemon never reached %s", boundary)
		}

		time.Sleep(10 * time.Millisecond)
	}
	// The daemon is paused here. Use the physical process table, not another daemon RPC.
	before := stage5WorkerPIDs(t, workerCommand)
	if len(before) > 1 || (boundary == wakeSpawned && len(before) != 1) {
		t.Fatalf("unexpected VM workers at %s: %v", boundary, before)
	}

	if err := isolatedProcess(t, daemon.Pid, e2eSuite.binary+" __daemon").Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}

	waitForStage5Restart(t, daemon.Pid)

	if boundary == wakeSpawned {
		// Adoption must not spawn a replacement while this known healthy worker is alive.
		next := guestBootID(t, host)

		after := stage5WorkerPIDs(t, workerCommand)
		if !bootPattern.MatchString(next) || next == originalBoot || len(after) != 1 || after[0] != before[0] {
			t.Fatalf("boot adoption replaced or duplicated worker: %v/%q -> %v/%q", before, originalBoot, after, next)
		}
	} else {
		verifyStage5StopRecovery(t, host, workerCommand, before)

		if next := guestBootID(t, host); !bootPattern.MatchString(next) || next == originalBoot {
			t.Fatalf("independent wake after %s reused old boot: %q -> %q", boundary, originalBoot, next)
		}
	}

	e2eSuite.cli(t, "host", "remove", host, "--yes", "--json")
	e2eSuite.removedHosts[host] = true
}

func stage5WorkerPIDs(t *testing.T, command string) []int {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	processes, err := e2eSuite.sbxrProcesses(ctx)
	if err != nil {
		t.Fatal(err)
	}

	var pids []int

	for _, process := range processes {
		if process.command == command {
			pids = append(pids, process.pid)
		}
	}

	return pids
}

func armStage5Boundary(t *testing.T, dir, boundary string, daemon *os.Process) string {
	t.Helper()

	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("refusing to arm outside a private host state directory: %s (%v)", dir, err)
	}

	arm := filepath.Join(dir, ".stage5-arm-"+boundary)

	reached := filepath.Join(dir, ".stage5-reached-"+boundary)
	if boundaryReached(t, reached) {
		t.Fatalf("stale crash marker: %s", reached)
	}

	file, err := os.OpenFile(arm, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.Remove(arm); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("disarm crash fixture: %v", err)
		}
		// Removing the arm first closes the race with rename: exactly one path can win.
		if _, err := os.Lstat(reached); err == nil {
			if daemon == nil {
				if err := os.Remove(reached); err != nil {
					t.Errorf("remove checkpoint marker: %v", err)
				}

				return
			}

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			processes, psErr := e2eSuite.sbxrProcesses(ctx)
			if psErr != nil {
				t.Errorf("verify paused daemon in cleanup: %v", psErr)
				return
			}

			for _, process := range processes {
				if process.pid == daemon.Pid && process.command == e2eSuite.binary+" __daemon" {
					if err := daemon.Signal(syscall.SIGKILL); err != nil && !errors.Is(err, os.ErrProcessDone) {
						t.Errorf("release paused isolated daemon: %v", err)
					}
				}
			}

			if err := os.Remove(reached); err != nil {
				t.Errorf("remove reached marker: %v", err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("inspect reached marker: %v", err)
		}
	})

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	return reached
}

func boundaryReached(t *testing.T, path string) bool {
	t.Helper()

	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}

	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() != 0 {
		t.Fatalf("invalid crash marker: %s (%v)", path, err)
	}

	return true
}

func verifyStage5StopRecovery(t *testing.T, host, command string, before []int) {
	t.Helper()

	deadline := time.Now().Add(time.Minute)

	var stopped time.Time

	for {
		pids := stage5WorkerPIDs(t, command)
		if len(pids) > 1 || (len(pids) == 1 && (len(before) == 0 || pids[0] != before[0])) {
			t.Fatalf("stop recovery created another VM without demand: %v -> %v", before, pids)
		}

		result := e2eSuite.cli(t, "host", "status", host, "--json")

		var observation stage5Status
		if err := json.Unmarshal([]byte(result.stdout), &observation); err != nil {
			t.Fatal(err)
		}

		if observation.Host.State == "stopped" && len(pids) == 0 {
			if stopped.IsZero() {
				stopped = time.Now()
			}

			if time.Since(stopped) > 2*shortIdle {
				return
			}
		} else if !stopped.IsZero() {
			t.Fatal("stop recovery resurrected the stopped VM without demand")
		}

		if time.Now().After(deadline) {
			t.Fatal("stop recovery did not converge to verified exit")
		}

		time.Sleep(100 * time.Millisecond)
	}
}
