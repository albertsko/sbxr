package daemon_test

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/vmrun"
	"github.com/albertsko/sbxr/internal/local/vmstore"
)

//nolint:paralleltest // Replace a private native job while an old VM host owns its disk.
func TestDaemonUpgradeSurvival(t *testing.T) {
	for _, name := range []string{"steady", "pending_start"} {
		t.Run(name, func(t *testing.T) {
			host := fixture.NewNativeUnit(t)

			ref, shutdown := fixture.WorkloadImage(t)
			defer shutdown()

			createVM(t, host.VM, ref, "old")
			host.MustRun(t, "vm", "start", "old")
			identity := host.HostProcess(t, "old")
			launches := host.Launches(t)

			var pending *pendingStart

			if name == "pending_start" {
				createVM(t, host.VM, ref, "pending")
				pending = freezePendingStart(t, host, "pending")
			}

			host.Upgrade(t)
			listed := runConcurrentList(t, host.VM)

			if pending != nil {
				deadline := time.Now().Add(5 * time.Second)
				detached := false

				for time.Now().Before(deadline) {
					if _, err := (daemon.Client{Run: host.Run}).Probe(t.Context()); err != nil {
						detached = true
						break
					}

					time.Sleep(10 * time.Millisecond)
				}

				if !detached {
					t.Fatal("upgrade did not close admission while start waited for readiness")
				}

				pending.assertHeld(t, host)
				pending.resume(t)

				if err := <-pending.started; err != nil {
					t.Fatalf("start across detach: %v", err)
				}
			}

			listed()
			host.Wait(t, "0.2.1")

			if got := host.Launches(t); got != launches+1 {
				t.Fatalf("concurrent upgrade launches: got %d want %d", got, launches+1)
			}

			waitInventory(t, host, func(entries []daemon.Entry) bool {
				for _, entry := range entries {
					if entry.Name == "old" {
						return entry.State == daemonRunning && entry.Version == "0.2.0"
					}
				}

				return false
			})

			if got := host.HostProcess(t, "old"); got != identity {
				t.Fatalf("upgrade replaced old VM host: %+v -> %+v", identity, got)
			}

			if pending != nil {
				pending.assertRunning(t, host)
			}

			output, err := host.Command(t, "vm", "exec", "old", "--", "/workload", "echo", "old-host")

			exited, ok := errors.AsType[*exec.ExitError](err)
			if !ok || exited.ExitCode() != 7 || !strings.Contains(output, `ARGS ["old-host"]`) {
				t.Fatalf("new CLI to old host: %v %q", err, output)
			}

			host.MustRun(t, "vm", "stop", "old")
			host.Restart(t)
		})
	}
}

func runConcurrentList(t *testing.T, host fixture.VM) func() {
	t.Helper()

	results := make(chan error, 2)

	for range 2 {
		go func() { _, err := host.Command(t, "vm", "ls", "--json"); results <- err }()
	}

	return func() {
		t.Helper()

		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
	}
}

type pendingStart struct {
	host    fixture.ProcessIdentity
	child   fixture.ProcessIdentity
	started <-chan error
	resume  func(*testing.T)
	name    string
}

func freezePendingStart(t *testing.T, host fixture.NativeUnit, name string) *pendingStart {
	t.Helper()

	started := make(chan error, 1)

	go func() { _, err := host.Command(t, "vm", "start", name); started <- err }()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	if err := fixture.WaitForControl(ctx, filepath.Join(host.Run, "vms", name, "ctl.sock")); err != nil {
		t.Fatal(err)
	}

	identity := host.HostProcess(t, name)

	child := host.ChildProcess(t, name)
	if err := child.Signal(t.Context(), syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}

	resumed := false

	t.Cleanup(func() {
		if resumed {
			return
		}

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		same, err := child.Matches(ctx)
		if err != nil {
			t.Errorf("check paused child during cleanup: %v", err)
			return
		}

		if !same {
			return
		}

		if err := child.Signal(ctx, syscall.SIGCONT); err != nil {
			t.Errorf("resume owned paused child: %v", err)
		}
	})
	pending := &pendingStart{host: identity, child: child, started: started, name: name, resume: func(t *testing.T) {
		t.Helper()

		if resumed {
			t.Fatal("pending VM child was already resumed")
		}

		if err := child.Signal(t.Context(), syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}

		resumed = true
	}}
	pending.assertHeld(t, host)

	return pending
}

func (p *pendingStart) assertHeld(t *testing.T, host fixture.NativeUnit) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	paused := false

	for time.Now().Before(deadline) {
		output, err := exec.CommandContext(t.Context(), "ps", "-p", strconv.Itoa(p.child.PID), "-o", "state=").Output()
		if err != nil {
			t.Fatalf("inspect paused VM child: %v", err)
		}

		if strings.HasPrefix(strings.TrimSpace(string(output)), "T") {
			paused = true
			break
		}

		time.Sleep(time.Millisecond)
	}

	if !paused {
		t.Fatal("VM child did not reach the held boot barrier")
	}

	store := vmstore.Store{State: host.State, Cache: "", Run: host.Run}

	status, err := vmrun.Status(t.Context(), store, p.name)
	if err != nil || status.State != "starting" {
		t.Fatalf("host crossed readiness before the held barrier: %+v %v", status, err)
	}

	select {
	case err := <-p.started:
		t.Fatalf("start completed before readiness barrier: %v", err)
	default:
	}
}

func (p *pendingStart) assertRunning(t *testing.T, host fixture.NativeUnit) {
	t.Helper()
	waitInventory(t, host, func(entries []daemon.Entry) bool {
		for _, entry := range entries {
			if entry.Name == p.name {
				return entry.State == daemonRunning
			}
		}

		return false
	})

	if got := host.HostProcess(t, p.name); got != p.host {
		t.Fatalf("pending host replaced: %+v -> %+v", p.host, got)
	}

	host.MustRun(t, "vm", "exec", p.name, "--", "/workload", "process")
}

func createVM(t *testing.T, host fixture.VM, ref, name string) {
	t.Helper()
	host.MustRun(t, "vm", "create", name, "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, name)
}
