package daemon

import (
	"context"
	"errors"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func (actor *host) prepareStop(candidate idle.PrepareRequest, binding bootControl, tracker *idle.Tracker) {
	client := guestclient.New(actor.agentSocket())
	started := time.Now()
	wire, received, err := client.PrepareIdleStopTimed(actor.ctx, guestapi.IdleIdentity{
		Version:       guestapi.ActivityVersion,
		BootID:        candidate.BootID,
		ObserverEpoch: uint64(candidate.ObserverEpoch),
		Sequence:      uint64(candidate.GuestSequence),
	}, binding.Token)
	elapsed := received.Sub(started)
	actor.auditTransition(
		audit.IdleStopStarted,
		candidate.TransitionID,
		candidate.RuntimeEpoch,
		audit.IdleTimeout,
		audit.Started,
		elapsed,
	)

	if err != nil {
		actor.mu.Lock()
		input := transitionEvent(idle.EventFencePrepared, candidate.TransitionID, false)
		input.Reason = idle.ReasonFenceRejected
		actor.idleEventLocked(input)
		actor.mu.Unlock()
		actor.auditTransition(
			audit.IdleStopFailed,
			candidate.TransitionID,
			candidate.RuntimeEpoch,
			audit.IdleTimeout,
			audit.Failed,
			elapsed,
		)

		return
	}

	ctx, cancel := context.WithTimeout(actor.ctx, actor.daemon.stopTimeout)
	defer cancel()

	// Reserve one commit RPC budget for transit. The guest still checks its own issuance deadline.
	fence := idle.Fence{
		Token:         wire.Fence,
		TransitionID:  candidate.TransitionID,
		RuntimeEpoch:  candidate.RuntimeEpoch,
		BootID:        wire.BootID,
		ObserverEpoch: idle.ObserverEpoch(wire.ObserverEpoch),
		GuestSequence: idle.MutationSequence(wire.Sequence),
		Deadline:      idleCommitDeadline(received),
	}

	actor.mu.Lock()
	actor.admission.mu.Lock()
	sealed := actor.acceptPrepareLocked(candidate, binding, tracker, wire, started, received, time.Now())

	input := transitionEvent(idle.EventFencePrepared, candidate.TransitionID, sealed)
	input.Fence, input.Host = fence, tracker.Snapshot()
	next := actor.idleEventLocked(input)

	persist := next.Effect == idle.EffectPersistIdleStop
	if persist {
		actor.ready.Store(false)
		actor.lifecycle = api.HostStateStopping
		actor.admission.demand = nil
	}
	actor.admission.mu.Unlock()

	if persist {
		nextVM := actor.vm
		nextVM.Intent = state.IntentIdleStop
		nextVM.TransitionID = uint64(candidate.TransitionID)
		nextVM.DesiredRunning = false

		err = actor.daemon.vms.Write(ctx, actor.name, nextVM)
		if err == nil {
			actor.vm = nextVM

			tracker.SealStop(candidate.RuntimeEpoch, candidate.TransitionID)

			actor.idleStopStarted = started
			actor.idleCommitting = true
		}

		next = actor.idleEventLocked(transitionEvent(idle.EventStopIntentPersisted, candidate.TransitionID, err == nil))
	}
	actor.mu.Unlock()

	if next.Effect != idle.EffectCommitIdleStop {
		abortErr := client.AbortIdleStop(actor.ctx, wire, binding.Token)

		actor.mu.Lock()
		if !persist && sealed {
			// No commit was sent and no stop intent was written. Only reopen this attempt's tracker.
			tracker.Reopen(candidate.RuntimeEpoch, candidate.TransitionID)
		}

		if abortErr != nil {
			actor.logger.WarnContext(actor.ctx, "unconfirmed idle prepare abort; guest reservation must expire")
		}

		input = transitionEvent(idle.EventStopAbortFinished, candidate.TransitionID, !persist)
		input.Host = tracker.Snapshot()
		actor.idleEventLocked(input)
		actor.mu.Unlock()
		actor.auditTransition(
			audit.IdleStopFailed,
			candidate.TransitionID,
			candidate.RuntimeEpoch,
			audit.IdleTimeout,
			audit.Failed,
			time.Since(started),
		)

		return
	}

	// Even a lost reply may mean shutdown started. Only verified VM exit or
	// explicit guest reconciliation permits the next generation to run.
	testBoundary(actor.paths.Dir, "stop_persisted")

	actor.mu.Lock()
	valid := !actor.closed && !actor.power.blocked && actor.control == binding && actor.idleState.Fence == fence &&
		actor.vm.Intent == state.IntentIdleStop && actor.vm.TransitionID == uint64(candidate.TransitionID) &&
		actor.vm.GuestBootID == binding.BootID && actor.vm.ControlToken == binding.Token &&
		actor.idleState.ConfigRevision == candidate.ConfigRevision && tracker.Snapshot() == input.Host &&
		validCommitWindow(actor.idleState.Guest, candidate, fence.Deadline, time.Now())
	actor.mu.Unlock()

	commitCtx, stopCommit := context.WithDeadline(ctx, fence.Deadline)
	defer stopCommit()

	if !valid || commitCtx.Err() != nil || !time.Now().Before(fence.Deadline) {
		// Durable intent already closed admission. Only authenticated recovery may reopen it.
		_ = client.AbortIdleStop(actor.ctx, wire, binding.Token)
	} else if err := client.CommitIdleStop(commitCtx, wire, binding.Token); err != nil {
		actor.logger.WarnContext(ctx, "conditional idle shutdown needs reconciliation")
	} else {
		testBoundary(actor.paths.Dir, "stop_requested")
	}

	actor.mu.Lock()
	actor.idleCommitting = false
	actor.reconcileAfter = time.Now().Add(guestapi.IdleFenceLifetime)
	actor.mu.Unlock()
}

func idleCommitDeadline(received time.Time) time.Time {
	return received.Add(guestapi.IdleFenceLifetime - time.Second)
}

// pollGuest immediately submits the guest result next, including failures. An unchanged host
// must not discard the outstanding candidate by evaluating the previous guest poll's age first.
func (actor *host) pollIdleHostLocked(snapshot idle.AdmissionSnapshot) {
	if actor.idleState.Candidate.TransitionID != 0 && actor.idleState.Host == snapshot {
		return
	}

	input := newIdleEvent(idle.EventHostSnapshot)
	input.Host = snapshot
	actor.idleEventLocked(input)
}

// Only called for an authenticated, nonce-echoing success. Prepare checks a new zero
// inventory at the guest gate. A failed poll or superseded candidate cannot be revived.
func (actor *host) acceptPrepareLocked(candidate idle.PrepareRequest, binding bootControl, tracker *idle.Tracker,
	wire guestapi.IdleStopResponse, started, received, now time.Time,
) bool {
	g := actor.idleState.Guest
	if wire.Fence == "" || wire.Version != guestapi.ActivityVersion || wire.BootID != candidate.BootID ||
		wire.ObserverEpoch != uint64(candidate.ObserverEpoch) || wire.Sequence != uint64(candidate.GuestSequence) ||
		!matchesStopObservation(g, candidate) || g.ReceivedAt.IsZero() || g.ReceivedAt.After(now) ||
		started.Sub(g.ReceivedAt) > idle.GuestSnapshotTTL || received.Before(started) || now.Before(received) ||
		!now.Before(idleCommitDeadline(received)) || !actor.sealCandidateLocked(candidate, binding, tracker) {
		return false
	}

	if g.ReceivedAt.Before(received) {
		actor.idleState.Guest = guestObservation(guestapi.GuestActivity{
			Version:       wire.Version,
			BootID:        wire.BootID,
			ObserverEpoch: wire.ObserverEpoch,
			Sequence:      wire.Sequence,
			Complete:      true,
			Counts:        guestapi.GuestCounts{},
			Reason:        "",
		}, binding.BootID, candidate.RuntimeEpoch, received)
	}

	return true
}

// The caller holds actor.mu and admission.mu. Never substitute a newer candidate or tracker after Prepare.
func (actor *host) sealCandidateLocked(candidate idle.PrepareRequest, binding bootControl, tracker *idle.Tracker) bool {
	if actor.closed || actor.power.blocked || actor.lifecycle != api.HostStateRunning || !actor.ready.Load() ||
		actor.control != binding || actor.idleState.Candidate != candidate || actor.admission.demand != tracker {
		return false
	}

	snapshot := tracker.Snapshot()

	return snapshot.RuntimeEpoch == candidate.RuntimeEpoch && snapshot.Sequence == candidate.HostSequence &&
		tracker.TryCommitStop(snapshot, candidate.TransitionID)
}

func validCommitWindow(g idle.ActivitySnapshot, candidate idle.PrepareRequest, deadline, now time.Time) bool {
	return now.Before(deadline) && matchesStopObservation(g, candidate) &&
		!now.Before(g.ReceivedAt) && now.Sub(g.ReceivedAt) <= idle.GuestSnapshotTTL
}

func matchesStopObservation(g idle.ActivitySnapshot, candidate idle.PrepareRequest) bool {
	return g.Complete && g.Reason == idle.ReasonNone && g.Counts.Empty() && g.RuntimeEpoch == candidate.RuntimeEpoch &&
		g.BootID == candidate.BootID && g.ObserverEpoch == candidate.ObserverEpoch &&
		g.Sequence == candidate.GuestSequence
}

// An expired uncommitted fence and a committed, draining boot both have a
// live PID. Only the former can prepare and abort a *new* authenticated fence.
// Never replay the lost commit, infer acceptance from elapsed time, or reboot.
func (actor *host) reconcileLiveIdleStop(ctx context.Context, binding bootControl, id uint64) {
	if binding.BootID == "" || binding.Token == [32]byte{} {
		return
	}

	client := guestclient.New(actor.agentSocket())

	activity, err := client.Activity(ctx)
	if err != nil || !activity.Complete || activity.BootID != binding.BootID ||
		activity.Counts != (guestapi.GuestCounts{}) {
		return
	}

	proof, err := client.PrepareIdleStop(ctx, guestapi.IdleIdentity{
		Version: activity.Version, BootID: activity.BootID,
		ObserverEpoch: activity.ObserverEpoch, Sequence: activity.Sequence,
	}, binding.Token)
	if err != nil {
		return
	}

	if err := client.AbortIdleStop(ctx, proof, binding.Token); err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.closed || actor.vm.Intent != state.IntentIdleStop || actor.vm.TransitionID != id ||
		actor.vm.GuestBootID != binding.BootID || actor.vm.ControlToken != binding.Token {
		return
	}

	for _, identity := range actor.vm.Processes {
		if state.VerifyProcess(identity) != nil {
			return
		}
	}

	if err := actor.closeNetworkLocked(); err != nil {
		return
	}

	if err := actor.adoptNetworkLocked(ctx); err != nil {
		actor.lifecycle = api.HostStateStopping
		return
	}

	next := actor.vm
	next.Intent = ""

	next.DesiredRunning = true
	if err := actor.daemon.vms.Write(ctx, actor.name, next); err != nil {
		actor.lifecycle = api.HostStateStopping
		return
	}

	actor.vm = next

	actor.control = bootControl{}
	if !actor.idleStopStarted.IsZero() {
		actor.auditTransition(
			audit.IdleStopFailed,
			idle.TransitionID(id),
			actor.idleState.RuntimeEpoch,
			audit.IdleTimeout,
			audit.Failed,
			time.Since(actor.idleStopStarted),
		)
		actor.idleStopStarted = time.Time{}
	}

	actor.idleEventLocked(transitionEvent(idle.EventStopFinished, idle.TransitionID(id), true))
	// A verified reattachment uses a fresh local tracker, not the sealed
	// outgoing generation. Preserve history, timeout and transition high-water.
	actor.idleState.WakeIntentPersisted = true
}

// A verification error alone is not evidence of exit. Require ESRCH or a new
// positively identified process at this PID, never EPERM or ambiguous metadata.
func confirmedExit(identity state.ProcessIdentity) bool {
	if errors.Is(syscall.Kill(identity.PID, 0), syscall.ESRCH) {
		return true
	}

	current, err := state.CaptureProcess(identity.PID, identity.Kind, identity.Generation)
	if errors.Is(err, syscall.ESRCH) {
		return true
	}

	return err == nil && (current.StartTime != identity.StartTime || current.BootSession != identity.BootSession)
}

func (actor *host) completeIdleExitLocked(ctx context.Context) bool {
	vm, ok := actor.process(state.ProcessVM)
	if !ok || !confirmedExit(vm) {
		return false
	}

	if err := actor.closeNetworkLocked(); err != nil {
		return false
	}

	if keeper, ok := actor.process(state.ProcessNetkeep); ok && !confirmedExit(keeper) {
		if err := signalVerified(keeper, syscall.SIGTERM); err != nil {
			return false
		}

		return false
	}

	next := actor.vm
	next.Intent = ""
	next.DesiredRunning = false
	next.GuestBootID = ""
	next.ControlToken = [32]byte{}

	next.Processes = nil
	if err := actor.daemon.vms.Write(ctx, actor.name, next); err != nil {
		return false
	}

	actor.vm = next
	actor.lifecycle = api.HostStateStopped
	actor.control = bootControl{}
	actor.ready.Store(false)
	epoch := actor.idleState.RuntimeEpoch
	id := idle.TransitionID(next.TransitionID)
	actor.idleEventLocked(transitionEvent(idle.EventStopFinished, id, true))

	if !actor.idleStopStarted.IsZero() {
		actor.auditTransition(
			audit.IdleStopCompleted,
			id,
			epoch,
			audit.IdleTimeout,
			audit.Completed,
			time.Since(actor.idleStopStarted),
		)
		actor.idleStopStarted = time.Time{}
	}

	return true
}
