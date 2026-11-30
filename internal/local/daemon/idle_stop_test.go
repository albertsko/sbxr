package daemon

import (
	"os/exec"
	"testing"

	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
)

// A real child can survive the supervisor losing a commit acknowledgement.
// Recovery must preserve its identity and never signal that child as a VM.
func TestAdoptConditionalStopPreservesLiveProcess(t *testing.T) {
	t.Parallel()

	service := newUnservedTestDaemon(t)
	if _, err := service.vms.EnsureHost(t.Context(), testHostName); err != nil {
		t.Fatal(err)
	}

	child := exec.CommandContext(t.Context(), "cat")

	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = input.Close() })

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	vm, err := state.CaptureProcess(child.Process.Pid, state.ProcessVM, 1)
	if err != nil {
		t.Fatal(err)
	}

	pending := state.VM{Generation: 1, GuestBootID: "boot-1", Processes: []state.ProcessIdentity{vm}, Intent: state.IntentIdleStop, TransitionID: 8}
	if err := service.vms.Write(t.Context(), testHostName, pending); err != nil {
		t.Fatal(err)
	}

	actor := &host{daemon: service, ctx: t.Context(), name: testHostName, vm: pending}
	if err := actor.adopt(t.Context()); err != nil {
		t.Fatal(err)
	}

	if actor.lifecycle != api.HostStateStopping || confirmedExit(vm) {
		t.Fatal("adoption did not preserve the live process")
	}

	saved, err := service.vms.Load(t.Context(), testHostName)
	if err != nil || saved.Intent != state.IntentIdleStop || saved.DesiredRunning || len(saved.Processes) != 1 {
		t.Fatal("adoption changed the pending conditional intent")
	}

	if err := input.Close(); err != nil {
		t.Fatal(err)
	}

	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}

	actor.checkProcesses()

	saved, err = service.vms.Load(t.Context(), testHostName)
	if err != nil || saved.Intent != "" || saved.DesiredRunning || len(saved.Processes) != 0 || saved.TransitionID != 8 {
		t.Fatal("normal child exit did not persist an off host")
	}
}
