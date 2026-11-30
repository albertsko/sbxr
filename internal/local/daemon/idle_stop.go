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
	ctx, cancel := context.WithTimeout(actor.ctx, actor.daemon.stopTimeout)
	defer cancel()
	started := time.Now()
	actor.auditTransition(audit.IdleStopStarted, candidate.TransitionID, candidate.RuntimeEpoch, audit.IdleTimeout, audit.Started, 0)
	client := guestclient.New(actor.agentSocket())
	wire, err := client.PrepareIdleStop(ctx, guestapi.IdleIdentity{
		Version: guestapi.ActivityVersion, BootID: candidate.BootID, ObserverEpoch: uint64(candidate.ObserverEpoch), Sequence: uint64(candidate.GuestSequence),
	}, binding.Token)
	if err != nil {
		actor.mu.Lock()
		actor.idleEventLocked(idle.LifecycleInput{Event: idle.EventFencePrepared, TransitionID: candidate.TransitionID, Reason: idle.ReasonFenceRejected})
		actor.mu.Unlock()
		actor.auditTransition(audit.IdleStopFailed, candidate.TransitionID, candidate.RuntimeEpoch, audit.IdleTimeout, audit.Failed, time.Since(started))
		return
	}

	// The guest enforces its own expiry. This local deadline also accounts for
	// time spent sending the request and waiting to reacquire the host lock.
	fence := idle.Fence{Token: wire.Fence, TransitionID: candidate.TransitionID, RuntimeEpoch: candidate.RuntimeEpoch,
		BootID: wire.BootID, ObserverEpoch: idle.ObserverEpoch(wire.ObserverEpoch), GuestSequence: idle.MutationSequence(wire.Sequence), Deadline: started.Add(time.Second)}

	actor.mu.Lock()
	actor.admission.mu.Lock()
	sealed := false
	if !actor.closed && actor.lifecycle == api.HostStateRunning && actor.ready.Load() && actor.control == binding &&
		actor.idleState.Candidate == candidate && actor.admission.demand == tracker {
		snapshot := tracker.Snapshot()
		if snapshot.Sequence == candidate.HostSequence {
			sealed = tracker.TryCommitStop(snapshot, candidate.TransitionID)
		}
	}
	next := actor.idleEventLocked(idle.LifecycleInput{Event: idle.EventFencePrepared, TransitionID: candidate.TransitionID,
		Fence: fence, Host: tracker.Snapshot(), Succeeded: sealed})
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
		next = actor.idleEventLocked(idle.LifecycleInput{Event: idle.EventStopIntentPersisted, TransitionID: candidate.TransitionID, Succeeded: err == nil})
	}
	actor.mu.Unlock()
	if next.Effect != idle.EffectCommitIdleStop {
		abortErr := client.AbortIdleStop(ctx, wire, binding.Token)
		actor.mu.Lock()
		if !persist && sealed && abortErr == nil {
			tracker.Reopen(candidate.RuntimeEpoch, candidate.TransitionID)
		}
		actor.idleEventLocked(idle.LifecycleInput{Event: idle.EventStopAbortFinished, TransitionID: candidate.TransitionID,
			Succeeded: !persist && abortErr == nil, Host: tracker.Snapshot()})
		actor.mu.Unlock()
		actor.auditTransition(audit.IdleStopFailed, candidate.TransitionID, candidate.RuntimeEpoch, audit.IdleTimeout, audit.Failed, time.Since(started))
		return
	}

	// Even a lost reply may mean shutdown started. Only verified VM exit or
	// explicit guest reconciliation permits the next generation to run.
	stage5TestBoundary(actor.paths.Dir, "stop_persisted")
	if err := client.CommitIdleStop(ctx, wire, binding.Token); err != nil {
		actor.logger.WarnContext(ctx, "conditional idle shutdown needs reconciliation")
	} else {
		stage5TestBoundary(actor.paths.Dir, "stop_requested")
	}
	actor.mu.Lock()
	actor.idleCommitting = false
	actor.reconcileAfter = time.Now().Add(3 * time.Second)
	actor.mu.Unlock()
}

// An expired uncommitted fence and a committed, draining boot both have a
// live PID. Only the former can prepare and abort a *new* authenticated fence.
// Never replay the lost commit, infer acceptance from elapsed time, or reboot.
func (actor *host) reconcileLiveIdleStop(ctx context.Context, binding bootControl, id uint64) {
	if binding.BootID == "" || binding.Token == [32]byte{} {
		return
	}
	client := guestclient.New(actor.agentSocket())
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	activity, err := client.Activity(ctx)
	if err != nil || !activity.Complete || activity.BootID != binding.BootID || activity.Counts != (guestapi.GuestCounts{}) {
		return
	}
	proof, err := client.PrepareIdleStop(ctx, guestapi.IdleIdentity{Version: activity.Version, BootID: activity.BootID,
		ObserverEpoch: activity.ObserverEpoch, Sequence: activity.Sequence}, binding.Token)
	if err != nil {
		return
	}
	if err := client.AbortIdleStop(ctx, proof, binding.Token); err != nil {
		return
	}
	actor.mu.Lock()
	defer actor.mu.Unlock()
	if actor.closed || actor.vm.Intent != state.IntentIdleStop || actor.vm.TransitionID != id || actor.vm.GuestBootID != binding.BootID {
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
		actor.auditTransition(audit.IdleStopFailed, idle.TransitionID(id), actor.idleState.RuntimeEpoch, audit.IdleTimeout, audit.Failed, time.Since(actor.idleStopStarted))
		actor.idleStopStarted = time.Time{}
	}
	actor.idleEventLocked(idle.LifecycleInput{Event: idle.EventStopFinished, TransitionID: idle.TransitionID(id), Succeeded: true})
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
	actor.idleEventLocked(idle.LifecycleInput{Event: idle.EventStopFinished, TransitionID: id, Succeeded: true})
	if !actor.idleStopStarted.IsZero() {
		actor.auditTransition(audit.IdleStopCompleted, id, epoch, audit.IdleTimeout, audit.Completed, time.Since(actor.idleStopStarted))
		actor.idleStopStarted = time.Time{}
	}
	return true
}
