package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/egress/policy"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestAdoptProtocolMismatchRequiresRestart(t *testing.T) {
	t.Parallel()

	for _, protocol := range []uint16{0, guestapi.ProtocolVersion + 1} {
		for _, intent := range []state.IntentKind{"", state.IntentIdleStop, state.IntentWake} {
			t.Run(fmt.Sprintf("%d/%s", protocol, intent), func(t *testing.T) {
				t.Parallel()
				testProtocolFence(t, protocol, intent)
			})
		}
	}
}

func testProtocolFence(t *testing.T, protocol uint16, intent state.IntentKind) *host {
	t.Helper()
	actor := newReadinessHost(t)
	actor.daemon = newUnservedTestDaemon(t)
	actor.name = testHostName
	actor.logger = actor.daemon.logger
	actor.ctx = t.Context()
	actor.vm.AgentProtocol = protocol
	actor.vm.Intent = intent
	child := exec.CommandContext(t.Context(), "cat")

	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- child.Wait() }()

	t.Cleanup(func() { _ = input.Close(); <-done })

	// Wait for cat to run before capturing its executable during the Linux exec transition.
	if _, err := fmt.Fprintln(input, "ready"); err != nil {
		t.Fatal(err)
	}

	if line, err := bufio.NewReader(output).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("wait for cat readiness: got %q, err %v", line, err)
	}

	worker, err := state.CaptureProcess(child.Process.Pid, state.ProcessVM, actor.vm.Generation)
	if err != nil {
		t.Fatal(err)
	}

	actor.vm.Processes = []state.ProcessIdentity{worker}
	before := slices.Clone(actor.vm.Processes)
	marker := actor.vm.DataDiskInit

	network := actor.network
	for range 2 {
		if err := actor.adopt(t.Context()); err != nil {
			t.Fatalf("incompatible host prevented daemon startup: %v", err)
		}
	}

	if !strings.Contains(actor.status().Failure, "restart required") {
		t.Fatalf("missing restart status: %q", actor.status().Failure)
	}

	actor.checkProcesses()
	actor.mu.Lock()
	err = actor.spawnForWakeLocked(t.Context(), idle.TransitionID(1))
	actor.mu.Unlock()

	if err == nil || !strings.Contains(err.Error(), "restart required") {
		t.Fatalf("start returned %v", err)
	}

	if !slices.Equal(before, actor.vm.Processes) {
		t.Fatal("worker identity changed")
	}

	if err := state.VerifyProcess(worker); err != nil {
		t.Fatal(err)
	}

	if actor.network != network || actor.vm.DataDiskInit != marker {
		t.Fatal("adoption enabled runtime or formatting")
	}

	return actor
}

func TestAdoptProtocolUnaffectedPeerAndTransportFailures(t *testing.T) {
	t.Parallel()
	fenced := testProtocolFence(t, 0, "")
	peer := newReadinessHost(t)
	peer.daemon = fenced.daemon
	peer.name = "peer"
	peer.logger = peer.daemon.logger
	peer.ctx = t.Context()

	peer.egressPolicy = policy.Closed(1)
	if err := os.MkdirAll(peer.daemon.vmRuntimeDir(peer.name), 0o700); err != nil {
		t.Fatal(err)
	}

	workers := recoverSpawnedWorker(t, peer)
	for _, failure := range []string{"EOF", "connection reset by peer", "context deadline exceeded"} {
		peer.mu.Lock()
		peer.failure = failure
		fenced := peer.fenceProtocolLocked()
		peer.mu.Unlock()

		if fenced || !slices.Equal(workers, peer.vm.Processes) {
			t.Fatalf("transport failure %q was treated as protocol evidence", failure)
		}
	}

	if !strings.Contains(fenced.status().Failure, "restart required") {
		t.Fatal("peer adoption cleared the incompatible host fence")
	}
}

func TestAdoptProtocolStopTimeoutPreservesIdentity(t *testing.T) {
	t.Parallel()
	actor := newReadinessHost(t)
	actor.daemon = newUnservedTestDaemon(t)
	actor.name = testHostName
	actor.logger = actor.daemon.logger
	actor.ctx = t.Context()

	actor.network = nil
	if _, err := actor.daemon.vms.EnsureHost(t.Context(), actor.name); err != nil {
		t.Fatal(err)
	}

	child := exec.CommandContext(t.Context(), "sh", "-c", "trap '' TERM; echo ready; cat")

	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	if _, err := bufio.NewReader(output).ReadString('\n'); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- child.Wait() }()

	t.Cleanup(func() { _ = input.Close(); _ = child.Process.Kill(); <-done })

	worker, err := state.CaptureProcess(child.Process.Pid, state.ProcessVM, actor.vm.Generation)
	if err != nil {
		t.Fatal(err)
	}

	actor.vm.Processes = []state.ProcessIdentity{worker}
	if err := actor.adopt(t.Context()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	if err := actor.stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stop returned %v", err)
	}

	if !slices.Equal(actor.vm.Processes, []state.ProcessIdentity{worker}) {
		t.Fatal("stop timeout lost live worker identity")
	}

	if err := state.VerifyProcess(worker); err != nil {
		t.Fatalf("stop escalated after its deadline: %v", err)
	}

	saved, err := actor.daemon.vms.Load(t.Context(), actor.name)
	if err != nil || !slices.Equal(saved.Processes, actor.vm.Processes) {
		t.Fatalf("durable worker identity lost: %v", err)
	}

	actor.mu.Lock()
	err = actor.spawnForWakeLocked(t.Context(), 1)
	actor.mu.Unlock()

	if err == nil || !strings.Contains(err.Error(), "restart required") {
		t.Fatalf("start after timeout returned %v", err)
	}

	if err := input.Close(); err != nil {
		t.Fatal(err)
	}

	if err := actor.stop(t.Context()); err != nil {
		t.Fatalf("stop after delayed exit: %v", err)
	}

	if len(actor.vm.Processes) != 0 || actor.status().Failure != "" {
		t.Fatal("confirmed exit did not clear the fence")
	}
}

func TestAdoptProtocolReusedPIDIsNotFencedOrSignaled(t *testing.T) {
	t.Parallel()
	actor := newReadinessHost(t)

	identity, err := state.CaptureProcess(os.Getpid(), state.ProcessVM, actor.vm.Generation)
	if err != nil {
		t.Fatal(err)
	}

	identity.StartTime++

	actor.vm.Processes = []state.ProcessIdentity{identity}
	if actor.fenceProtocolLocked() {
		t.Fatal("PID reuse was classified as a live incompatible worker")
	}

	if err := actor.terminateProcessesLocked(t.Context()); err != nil {
		t.Fatal(err)
	}

	if len(actor.vm.Processes) != 0 {
		t.Fatal("exited identity was retained")
	}
}

func TestStopPersistsConfirmedExitAfterShutdownError(t *testing.T) {
	t.Parallel()

	actor := newReadinessHost(t)
	actor.daemon = newUnservedTestDaemon(t)
	actor.name = testHostName
	actor.logger = actor.daemon.logger
	actor.ctx = t.Context()
	actor.network = nil

	actor.vm.AgentProtocol = guestapi.ProtocolVersion
	if _, err := actor.daemon.vms.EnsureHost(t.Context(), actor.name); err != nil {
		t.Fatal(err)
	}

	child := exec.CommandContext(t.Context(), "cat")

	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- child.Wait() }()

	t.Cleanup(func() { _ = input.Close(); _ = child.Process.Kill(); <-done })

	worker, err := state.CaptureProcess(child.Process.Pid, state.ProcessVM, actor.vm.Generation)
	if err != nil {
		t.Fatal(err)
	}

	actor.vm.Processes = []state.ProcessIdentity{worker}
	if err := actor.stop(t.Context()); err == nil || !strings.Contains(err.Error(), "request guest shutdown") {
		t.Fatalf("missing shutdown diagnostic: %v", err)
	}

	if !confirmedExit(worker) {
		t.Fatal("worker exit was not confirmed")
	}

	saved, err := actor.daemon.vms.Load(t.Context(), actor.name)
	if err != nil {
		t.Fatal(err)
	}

	if saved.DesiredRunning || len(saved.Processes) != 0 || saved.GuestBootID != "" ||
		saved.ControlToken != [32]byte{} || actor.status().Failure != "" {
		t.Fatalf("confirmed exit did not persist stopped state: processes=%v", saved.Processes)
	}

	actor.vm = saved
	actor.effective = nil
	actor.mu.Lock()
	err = actor.spawnForWakeLocked(t.Context(), 1)
	actor.mu.Unlock()

	if err == nil || !strings.Contains(err.Error(), "config is not valid") {
		t.Fatalf("start did not pass worker reconciliation: %v", err)
	}
}

func TestAdoptProtocolFenceSurvivesWorkerExitAndReload(t *testing.T) {
	t.Parallel()

	actor := testProtocolFence(t, 0, "")

	actor.network = nil
	if actor.vm.DesiredRunning {
		t.Fatal("protocol fence did not suspend automatic recovery")
	}

	worker := actor.vm.Processes[0]
	if err := signalVerified(worker, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	if err := waitProcessExit(t.Context(), worker, 5*time.Second); err != nil {
		t.Fatal(err)
	}

	actor.checkProcesses()

	saved, err := actor.daemon.vms.Load(t.Context(), actor.name)
	if err != nil {
		t.Fatal(err)
	}

	if saved.DesiredRunning || !saved.RestartRequired ||
		!slices.Equal(saved.Processes, []state.ProcessIdentity{worker}) {
		t.Fatal("fence lost suspended recovery or worker identity")
	}

	fresh := newReadinessHost(t)
	fresh.daemon, fresh.name, fresh.ctx, fresh.logger = actor.daemon, actor.name, t.Context(), actor.logger
	fresh.vm = saved

	fresh.network = nil
	if err := fresh.adopt(t.Context()); err != nil {
		t.Fatal(err)
	}

	fresh.checkProcesses()

	if !slices.Equal(fresh.vm.Processes, saved.Processes) || fresh.vm.Generation != saved.Generation {
		t.Fatal("reload reconciled or replaced a fenced worker without manual stop")
	}

	if err := fresh.stop(t.Context()); err != nil {
		t.Fatal(err)
	}

	if fresh.vm.RestartRequired {
		t.Fatal("manual stop did not clear the durable protocol fence")
	}

	fresh.effective = nil
	fresh.mu.Lock()
	err = fresh.spawnForWakeLocked(t.Context(), 1)
	fresh.mu.Unlock()

	if err == nil || !strings.Contains(err.Error(), "config is not valid") {
		t.Fatalf("manual stop/start did not clear the fence: %v", err)
	}
}
