package daemon

import (
	"os/exec"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestSlowPrepareCannotSealSupersededHostCandidate(t *testing.T) {
	t.Parallel()

	tracker := idle.NewTracker()
	if err := tracker.Open(1); err != nil {
		t.Fatal(err)
	}

	tracker.SetComplete(1, true, idle.ReasonNone)

	binding := bootControl{BootID: "test-boot", Token: [32]byte{1}}
	candidate := idle.PrepareRequest{
		RuntimeEpoch: 1,
		TransitionID: 2,
		BootID:       binding.BootID,
		HostSequence: tracker.Snapshot().Sequence,
	}
	actor := &host{control: binding, lifecycle: api.HostStateRunning}
	actor.ready.Store(true)
	actor.admission.demand = tracker
	actor.idleState.Candidate = candidate
	actor.idleState.Candidate.TransitionID++

	if actor.sealCandidateLocked(candidate, binding, tracker) || !tracker.Snapshot().Accepting {
		t.Fatal("late prepare sealed a newer attempt")
	}

	actor.idleState.Candidate = candidate
	if !actor.sealCandidateLocked(candidate, binding, tracker) {
		t.Fatal("matching host candidate did not seal")
	}
}

func TestCommitWindowRequiresFreshMatchingEvidence(t *testing.T) {
	t.Parallel()

	start := time.Now()
	received := start.Add(2 * time.Second)

	deadline := idleCommitDeadline(received)
	if !deadline.After(received) || deadline.Sub(received) >= 3*time.Second {
		t.Fatal("slow prepare lost its commit budget or failed to reserve transit time")
	}

	candidate := idle.PrepareRequest{RuntimeEpoch: 1, BootID: "prepared-boot", ObserverEpoch: 2, GuestSequence: 3}

	g := idle.ActivitySnapshot{
		RuntimeEpoch:  1,
		BootID:        candidate.BootID,
		ObserverEpoch: 2,
		Sequence:      3,
		Complete:      true,
		Reason:        idle.ReasonNone,
		ReceivedAt:    start,
	}
	if !validCommitWindow(g, candidate, deadline, received) ||
		validCommitWindow(g, candidate, deadline, start.Add(idle.GuestSnapshotTTL+1)) {
		t.Fatal("receipt changed the freshness of the guest observation")
	}

	g.ReceivedAt = received
	if validCommitWindow(g, candidate, deadline, deadline) {
		t.Fatal("expired fence passed the final consume check")
	}

	g.Sequence++
	if validCommitWindow(g, candidate, deadline, received) {
		t.Fatal("a fresh but different observation replaced the candidate")
	}
}

func TestFiveSecondPrepareRequiresUnbrokenEvidence(t *testing.T) {
	t.Parallel()

	for _, change := range []string{
		"stable", "failed poll then good poll", "guest busy", "guest sequence", "different boot",
		"observer", "host sequence", "stale at send", "late consumption", "empty proof",
	} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()

			tracker := idle.NewTracker()
			if err := tracker.Open(1); err != nil {
				t.Fatal(err)
			}

			tracker.SetComplete(1, true, idle.ReasonNone)

			received := time.Now()
			start := received.Add(-5 * time.Second)
			h := tracker.Snapshot()
			b := bootControl{BootID: "five-second-boot", Token: [32]byte{1}}
			g := idle.ActivitySnapshot{
				Complete:      true,
				Reason:        idle.ReasonNone,
				BootID:        b.BootID,
				RuntimeEpoch:  h.RuntimeEpoch,
				Sequence:      3,
				ObserverEpoch: 2,
				ReceivedAt:    start,
			}
			actor := &host{control: b, lifecycle: api.HostStateRunning}
			actor.ready.Store(true)
			actor.admission.demand = tracker
			actor.idleState = idle.LifecycleState{
				Lifecycle:    idle.LifecycleRunning,
				Phase:        idle.PhaseCountdown,
				Reason:       idle.ReasonNone,
				RuntimeEpoch: h.RuntimeEpoch,
				Guest:        g,
				Host:         h,
				Timeout:      time.Second,
				QuietSince:   start.Add(-time.Second),
				Deadline:     start,
			}
			timer := newIdleEvent(idle.EventTimerFired)
			timer.At = start

			prep, err := idle.Transition(actor.idleState, timer)
			if err != nil || prep.Effect != idle.EffectPrepareIdleStop {
				t.Fatalf("no original prepare: %+v %v", prep, err)
			}

			actor.idleState = prep.State
			candidate := prep.Prepare

			// No new guest poll is required to manufacture freshness while Prepare runs.
			actor.pollIdleHostLocked(h)

			timer.At, timer.TimerEpoch = received, prep.State.TimerEpoch
			if next := actor.idleEventLocked(
				timer,
			); next.Effect != idle.EffectNone || next.State.Candidate != candidate ||
				next.State.Guest.ReceivedAt != start {
				t.Fatal("timer or unchanged host snapshot lost, replaced or refreshed the candidate")
			}

			wire := guestapi.IdleStopResponse{
				Version:       guestapi.ActivityVersion,
				BootID:        b.BootID,
				ObserverEpoch: 2,
				Sequence:      3,
				Fence:         "verified-nonce",
			}
			poll := newIdleEvent(idle.EventGuestSnapshot)
			poll.At, poll.Guest = received, g
			now := received

			switch change {
			case "failed poll then good poll":
				poll.Guest.Complete = false
				actor.idleEventLocked(poll)
				poll.Guest = g
				actor.idleEventLocked(poll)
			case "guest busy":
				poll.Guest.Counts.Containers++
				actor.idleEventLocked(poll)
			case "guest sequence":
				poll.Guest.Sequence++
				actor.idleEventLocked(poll)
			case "different boot":
				wire.BootID += "-new"
			case "observer":
				wire.ObserverEpoch++
			case "host sequence":
				h.Sequence++
				actor.pollIdleHostLocked(h)
			case "stale at send":
				actor.idleState.Guest.ReceivedAt = start.Add(-idle.GuestSnapshotTTL - 1)
			case "late consumption":
				now = idleCommitDeadline(received)
			case "empty proof":
				wire.Fence = ""
			}

			before := actor.idleState.Guest

			ok := actor.acceptPrepareLocked(candidate, b, tracker, wire, start, received, now)
			if change != "stable" {
				if ok || !tracker.Snapshot().Accepting || actor.idleState.Guest != before {
					t.Fatal("invalid proof sealed admission or refreshed a poll")
				}

				return
			}

			f := idle.Fence{
				Token:         wire.Fence,
				TransitionID:  candidate.TransitionID,
				RuntimeEpoch:  h.RuntimeEpoch,
				BootID:        b.BootID,
				ObserverEpoch: g.ObserverEpoch,
				GuestSequence: g.Sequence,
				Deadline:      idleCommitDeadline(received),
			}
			input := transitionEvent(idle.EventFencePrepared, candidate.TransitionID, ok)

			input.At, input.Host, input.Fence = now, tracker.Snapshot(), f
			if next := actor.idleEventLocked(
				input,
			); next.Effect != idle.EffectPersistIdleStop ||
				next.State.Guest.ReceivedAt != received {
				t.Fatal("affirmative five-second prepare did not yield a persistable exact fence")
			}

			input = transitionEvent(idle.EventStopIntentPersisted, candidate.TransitionID, true)

			input.At = now
			if next := actor.idleEventLocked(
				input,
			); next.Effect != idle.EffectCommitIdleStop ||
				!validCommitWindow(next.State.Guest, candidate, f.Deadline, now) {
				t.Fatal("slow valid prepare was not eligible for commit")
			}
		})
	}
}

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

	pending := state.VM{
		AgentProtocol: guestapi.ProtocolVersion,
		Generation:    1,
		GuestBootID:   "boot-1",
		Processes:     []state.ProcessIdentity{vm},
		Intent:        state.IntentIdleStop,
		TransitionID:  8,
	}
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
	if err != nil || saved.Intent != "" || saved.DesiredRunning || len(saved.Processes) != 0 ||
		saved.TransitionID != 8 {
		t.Fatal("normal child exit did not persist an off host")
	}
}
