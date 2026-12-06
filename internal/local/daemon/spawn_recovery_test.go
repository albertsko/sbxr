package daemon

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/albertsko/sbxr/internal/host/egress/policy"
	"github.com/albertsko/sbxr/internal/host/fdkeeper"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
)

func TestSpawnRecoveryQueuesDockerThroughNativeRefresh(t *testing.T) {
	t.Parallel()

	actor := newReadinessHost(t)
	actor.daemon = newUnservedTestDaemon(t)
	actor.name = testHostName
	actor.logger = actor.daemon.logger
	actor.ctx = t.Context()
	binding := actor.control
	actor.vm.Intent = state.IntentWake
	actor.vm.TransitionID = 1
	actor.vm.GuestBootID, actor.vm.ControlToken = "", [32]byte{}
	actor.control, actor.readiness = bootControl{}, readinessStamp{}
	generation := actor.vm.Generation

	if err := os.MkdirAll(actor.daemon.vmRuntimeDir(actor.name), 0o700); err != nil {
		t.Fatal(err)
	}

	actor.egressPolicy = policy.Closed(1)
	bootWorkers := recoverSpawnedWorker(t, actor)

	backend, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", actor.guestDockerSocket())
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()

	// The tagged native event loop registers process-wide signals outside the waiter bubble.
	dns := actor.daemon.dns
	dns.SetOverride([]netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:5301")}, true)

	events := make(chan nativePowerEvent, 1)
	events <- nativeRefresh

	refresh, done := context.WithCancel(t.Context())
	dns.processPower(refresh, actor.daemon, events, func(ctx context.Context, h *host, kind idle.ContinuityKind) {
		applyPowerEvent(ctx, h, kind)
		done()
	})

	synctest.Test(t, func(t *testing.T) {
		tracker := actor.admission.tracker()
		if !actor.power.blocked || actor.admission.acquireRuntime(tracker, "dns_queries") != nil {
			t.Fatal("startup refresh did not close runtime admission")
		}

		queue := func(ctx context.Context) <-chan error {
			t.Helper()

			dial, release := actor.reserveDocker()
			if release == nil {
				t.Fatal("recovery dropped Docker demand")
			}

			result := make(chan error, 1)

			go func() {
				conn, err := dial(ctx)
				if conn != nil {
					_ = conn.Close()
				}

				release()

				result <- err
			}()

			return result
		}

		client, cancel := context.WithCancel(t.Context())
		first, second := queue(client), queue(t.Context())

		synctest.Wait()

		if actor.vm.Generation != generation || tracker.Snapshot().Counts.DockerConnections != 2 {
			t.Fatal("pending callers were dispatched or spawned a replacement")
		}

		cancel()

		if !errors.Is(<-first, context.Canceled) || tracker.Snapshot().Counts.DockerConnections != 1 {
			t.Fatal("cancellation did not detach just the first waiter")
		}

		// Publish a matching stamp as the readiness owner would after clock and trust acknowledgement.
		actor.mu.Lock()
		actor.vm.GuestBootID, actor.vm.ControlToken = binding.BootID, binding.Token
		actor.control = binding
		actor.readiness, _ = actor.securityStampLocked()
		actor.power.blocked = false
		actor.vm.Intent = ""
		actor.admission.resume()
		actor.mu.Unlock()

		if err := <-second; err != nil {
			t.Fatalf("queued connection: %v", err)
		}

		if actor.vm.Generation != generation || !slices.Equal(bootWorkers, actor.vm.Processes) ||
			tracker.Snapshot().Counts.DockerConnections != 0 {
			t.Fatal("recovery replaced the worker or leaked demand")
		}
	})
}

// Keep a real child and descriptor custodian across adoption, without starting a VM.
func recoverSpawnedWorker(t *testing.T, actor *host) []state.ProcessIdentity {
	t.Helper()
	child := exec.CommandContext(t.Context(), "cat")

	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = input.Close(); _ = child.Wait() })

	vm, err := state.CaptureProcess(child.Process.Pid, state.ProcessVM, actor.vm.Generation)
	if err != nil {
		t.Fatal(err)
	}

	keeper, err := state.CaptureProcess(os.Getpid(), state.ProcessNetkeep, actor.vm.Generation)
	if err != nil {
		t.Fatal(err)
	}

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = unix.Close(fds[1]) })

	server, err := fdkeeper.Listen(
		fdkeeper.Config{SocketPath: actor.keeperSocket(), FD: fds[0], OwnerUID: uint32(os.Getuid())},
	)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- server.Serve(t.Context()) }()

	t.Cleanup(func() {
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	actor.vm.Processes = []state.ProcessIdentity{keeper, vm}

	actor.vm.AgentProtocol = guestapi.ProtocolVersion
	if _, err := actor.daemon.vms.EnsureHost(t.Context(), actor.name); err != nil {
		t.Fatal(err)
	}

	if err := actor.daemon.vms.Write(t.Context(), actor.name, actor.vm); err != nil {
		t.Fatal(err)
	}

	saved, err := actor.daemon.vms.Load(t.Context(), actor.name)
	if err != nil || saved.AgentProtocol != guestapi.ProtocolVersion ||
		!slices.Equal(saved.Processes, actor.vm.Processes) {
		t.Fatalf("spawn recovery lost protocol or worker identity: %v", err)
	}

	actor.vm.Processes[1].StartTime++
	if err := actor.adopt(t.Context()); err == nil {
		t.Fatal("changed worker identity was adopted")
	}

	actor.pauseForClockLocked()

	if actor.admission.acquireDemand("docker_connections") != nil {
		t.Fatal("unverified worker enabled recovery demand")
	}

	actor.admission.resume()

	actor.vm.Processes[1] = vm
	if err := actor.adopt(t.Context()); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { actor.mu.Lock(); defer actor.mu.Unlock(); _ = actor.closeNetworkLocked() })

	return slices.Clone(actor.vm.Processes)
}

func TestExplicitStopBeatsQueuedSpawnRecovery(t *testing.T) {
	t.Parallel()

	service := newUnservedTestDaemon(t)
	if _, err := service.vms.EnsureHost(t.Context(), testHostName); err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		actor := &host{
			ctx:       t.Context(),
			logger:    service.logger,
			daemon:    service,
			name:      testHostName,
			lifecycle: api.HostStateRunning,
			vm:        state.VM{DesiredRunning: true, Generation: 1, Intent: state.IntentWake},
		}
		actor.admission.pauseRuntime(true)

		dial, release := actor.reserveDocker()
		if release == nil {
			t.Fatal("expected a queued caller")
		}
		defer release()

		lateDial, lateRelease := actor.reserveDocker()
		if lateRelease == nil {
			t.Fatal("expected a second queued caller")
		}
		defer lateRelease()

		result := make(chan error, 1)

		go func() { _, err := dial(t.Context()); result <- err }()

		synctest.Wait()

		if err := actor.stop(t.Context()); err != nil {
			t.Fatal(err)
		}

		if err := <-result; !errors.Is(err, errWakeFailed) {
			t.Fatalf("stopped waiter returned %v", err)
		}

		if _, err := lateDial(t.Context()); !errors.Is(err, errWakeFailed) {
			t.Fatalf("pre-stop reservation started after stop: %v", err)
		}

		if actor.vm.DesiredRunning || actor.vm.Generation != 1 {
			t.Fatal("queued caller restarted stopped worker")
		}
	})
}
