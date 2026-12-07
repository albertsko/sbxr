package daemon_test

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/unixpeer"
)

//nolint:paralleltest // Replace a private native job while an old VM host owns its disk.
func TestDaemonUpgradeSurvival(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(strconv.FormatBool(pending), func(t *testing.T) {
			host := fixture.NewNativeUnit(t)

			ref, shutdown := fixture.WorkloadImage(t)
			defer shutdown()

			createVM(t, host.VM, ref, "old")
			host.MustRun(t, "vm", "start", "old")
			identity := hostIdentity(t, host, "old")

			var started chan error

			if pending {
				createVM(t, host.VM, ref, "pending")

				started = make(chan error, 1)

				go func() { _, err := host.Command(t, "vm", "start", "pending"); started <- err }()

				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()

				if err := fixture.WaitForControl(
					ctx,
					filepath.Join(host.Run, "vms", "pending", "ctl.sock"),
				); err != nil {
					t.Fatal(err)
				}
				// Freeze the host before native entry/readiness to make the upgrade race deterministic.
				pendingPID := hostIdentity(t, host, "pending").PID
				if err := syscall.Kill(pendingPID, syscall.SIGSTOP); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = syscall.Kill(pendingPID, syscall.SIGCONT) }()

				host.Upgrade(t)

				select {
				case err := <-started:
					t.Fatalf("start completed before upgrade/readiness barrier: %v", err)
				default:
				}
				// The replacement daemon waits for the admitted start before detaching.
				results := make(chan error, 2)

				for range 2 {
					go func() { _, err := host.Command(t, "vm", "ls", "--json"); results <- err }()
				}

				detachDeadline := time.Now().Add(5 * time.Second)
				detached := false

				for time.Now().Before(detachDeadline) {
					if _, err := (daemon.Client{Run: host.Run}).Probe(t.Context()); err != nil {
						detached = true
						break
					}

					time.Sleep(10 * time.Millisecond)
				}

				if !detached {
					t.Fatal("upgrade did not close admission while start waited for readiness")
				}

				if err := syscall.Kill(pendingPID, syscall.SIGCONT); err != nil {
					t.Fatal(err)
				}

				for range 2 {
					if err := <-results; err != nil {
						t.Fatal(err)
					}
				}

				if err := <-started; err != nil {
					t.Fatalf("start across detach: %v", err)
				}
			} else {
				host.Upgrade(t)

				results := make(chan error, 2)

				for range 2 {
					go func() { _, err := host.Command(t, "vm", "ls", "--json"); results <- err }()
				}

				for range 2 {
					if err := <-results; err != nil {
						t.Fatal(err)
					}
				}
			}

			host.Wait(t, "0.2.1")
			waitInventory(t, host, func(entries []daemon.Entry) bool {
				for _, entry := range entries {
					if entry.Name == "old" {
						return entry.State == daemonRunning && entry.Version == "0.2.0"
					}
				}

				return false
			})

			if got := hostIdentity(t, host, "old"); got != identity {
				t.Fatalf("upgrade replaced old VM host: %+v -> %+v", identity, got)
			}

			output, err := host.Command(t, "vm", "exec", "old", "--", "/workload", "echo", "old-host")

			exited, ok := errors.AsType[*exec.ExitError](err)
			if !ok || exited.ExitCode() != 7 || !strings.Contains(output, `ARGS ["old-host"]`) {
				t.Fatalf("new CLI to old host: %v %q", err, output)
			}

			host.MustRun(t, "vm", "stop", "old")
		})
	}
}

type processIdentity struct {
	PID    int
	Record string
}

func hostIdentity(t *testing.T, host fixture.NativeUnit, name string) processIdentity {
	t.Helper()
	// Read the kernel-authenticated peer, as the P1 lifecycle test does.
	conn, err := net.DialUnix(
		"unix",
		nil,
		&net.UnixAddr{Name: filepath.Join(host.Run, "vms", name, "ctl.sock"), Net: "unix"},
	)
	if err != nil {
		t.Fatal(err)
	}

	peer, err := unixpeer.Credentials(conn)
	_ = conn.Close()

	if err != nil {
		t.Fatal(err)
	}

	if int64(peer.UID) != int64(syscall.Getuid()) || peer.PID <= 0 {
		t.Fatalf("unexpected VM host peer: %+v", peer)
	}

	return processRecord(t, peer.PID)
}

func processRecord(t *testing.T, pid int) processIdentity {
	t.Helper()

	output, err := exec.CommandContext(t.Context(), "ps", "-p", strconv.Itoa(pid), "-o", "lstart=,command=").Output()
	if err != nil || len(output) == 0 {
		t.Fatalf("process identity: %v %s", err, output)
	}

	return processIdentity{PID: pid, Record: string(output)}
}

func childIdentity(t *testing.T, parent processIdentity) processIdentity {
	t.Helper()

	output, err := exec.CommandContext(t.Context(), "pgrep", "-P", strconv.Itoa(parent.PID)).Output()
	if err != nil {
		t.Fatal(err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil {
		t.Fatal(err)
	}

	identity := processRecord(t, pid)
	if !strings.Contains(identity.Record, "__vm ") {
		t.Fatalf("unexpected child: %+v", identity)
	}

	return identity
}

func createVM(t *testing.T, host fixture.VM, ref, name string) {
	t.Helper()
	host.MustRun(t, "vm", "create", name, "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, name)
}
