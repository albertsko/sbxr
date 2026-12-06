package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const bootToReadyTimeout = 120 * time.Second

var (
	errWakeFailed  = errors.New("host VM wake failed; retry later")
	errWakeTimeout = errors.New("host VM wake timed out; retry later")
)

func (actor *host) wake(ctx context.Context, reason audit.LifecycleReason, authority uint64) error {
	actor.mu.Lock()
	fenced := actor.fenceProtocolLocked()
	failure := actor.failure
	actor.mu.Unlock()

	if fenced {
		return errors.New(failure)
	}

	if authority != actor.adminEpoch.Load() {
		return errWakeFailed
	}

	if actor.ready.Load() {
		actor.mu.Lock()
		valid := authority == actor.adminEpoch.Load() && actor.ready.Load() &&
			actor.readyForReleaseLocked(actor.readiness)
		actor.mu.Unlock()

		if valid {
			return nil
		}
	}

	waiter, leader, err := actor.wakes.Join(time.Now(), idle.TransitionID(actor.transition.Load()))
	if err != nil {
		return errWakeFailed
	}

	if leader {
		go actor.runWake(waiter.TransitionID(), waiter.StartedAt(), authority, reason)
	}

	outcome, err := waiter.Wait(ctx)
	if err != nil {
		return fmt.Errorf("wait for host VM wake: %w", err)
	}

	switch outcome.Outcome {
	case idle.AttemptOutcomeReady:
		return nil // The leader linearized admission for all these waiters together.
	case idle.AttemptOutcomeTimedOut:
		return errWakeTimeout
	case idle.AttemptOutcomeFailed, idle.AttemptOutcomeNone:
		return errWakeFailed
	}

	return errWakeFailed
}

func (actor *host) runWake(id idle.TransitionID, started time.Time, authority uint64, reason audit.LifecycleReason) {
	epoch := actor.admission.tracker().Snapshot().RuntimeEpoch
	actor.auditTransition(audit.WakeStarted, id, epoch, reason, audit.Started, 0)

	err := actor.waitDrain(authority)

	var stamp readinessStamp

	if err == nil {
		stamp, err = actor.bootToReady(actor.ctx, id, started, authority)
	}

	actor.mu.Lock()
	defer actor.mu.Unlock()

	if err == nil &&
		(actor.adminEpoch.Load() != authority || stamp.runtime != epoch || !actor.readyForReleaseLocked(stamp)) {
		err = errWakeFailed
	}

	outcome, result, kind, why := idle.AttemptOutcomeReady, audit.Ready, audit.WakeReady, idle.ReasonNone
	if err != nil {
		outcome, result, kind, why = idle.AttemptOutcomeFailed, audit.Failed, audit.WakeFailed, idle.ReasonWakeFailed
		if errors.Is(err, context.DeadlineExceeded) {
			outcome, result, why = idle.AttemptOutcomeTimedOut, audit.TimedOut, idle.ReasonWakeTimeout
		}
	}

	end := time.Now()
	tracker := actor.admission.tracker()
	attempt := idle.AttemptResult{TransitionID: id, StartedAt: started, FinishedAt: end, Outcome: outcome, Reason: why}
	input := newIdleEvent(idle.EventWakeFinished)
	input.Attempt, input.At, input.RuntimeEpoch = attempt, end, epoch
	input.Host, input.ConfigRevision = tracker.Snapshot(), actor.idleState.ConfigRevision
	actor.idleEventLocked(input)

	if err != nil && len(actor.vm.Processes) == 0 && actor.vm.Intent == state.IntentWake &&
		actor.vm.TransitionID == uint64(id) {
		actor.vm.DesiredRunning = false
		actor.vm.Intent = ""
		actor.idleEventLocked(transitionEvent(idle.EventRuntimeOff, id, true))

		if writeErr := actor.daemon.vms.Write(actor.ctx, actor.name, actor.vm); writeErr != nil {
			actor.logger.ErrorContext(actor.ctx, "could not persist wake failure")
		}
	}

	actor.auditTransition(kind, id, epoch, reason, result, end.Sub(started))
	actor.wakes.Complete(id, outcome, why, end)

	if outcome == idle.AttemptOutcomeReady {
		actor.ready.Store(true)
	}
}

func (actor *host) waitDrain(authority uint64) error {
	ctx, cancel := context.WithTimeout(actor.ctx, actor.daemon.stopTimeout)
	defer cancel()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		actor.mu.Lock()
		draining := actor.lifecycle == api.HostStateStopping || actor.vm.Intent == state.IntentIdleStop
		actor.mu.Unlock()

		if authority != actor.adminEpoch.Load() {
			return errWakeFailed
		}

		if !draining {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for VM drain: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func (actor *host) bootToReady(
	ctx context.Context,
	id idle.TransitionID,
	started time.Time,
	authority uint64,
) (readinessStamp, error) {
	actor.mu.Lock()
	if actor.closed || actor.adminEpoch.Load() != authority || actor.lifecycle == api.HostStateStopping {
		actor.mu.Unlock()
		return readinessStamp{}, errWakeFailed
	}

	input := newIdleEvent(idle.EventWakeStarted)
	input.Attempt.TransitionID, input.Attempt.StartedAt = id, started
	actor.idleEventLocked(input)
	err := actor.spawnForWakeLocked(ctx, id)
	generation := actor.vm.Generation
	actor.mu.Unlock()

	if err != nil {
		return readinessStamp{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, bootToReadyTimeout)
	defer cancel()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		actor.mu.Lock()
		valid := actor.vm.Generation == generation && actor.vm.DesiredRunning && actor.adminEpoch.Load() == authority
		stamp := actor.readiness
		ready := valid && actor.readyForReleaseLocked(stamp)
		refresh := valid && !ready && actor.control.BootID != "" && !actor.power.blocked && !actor.power.suspended
		actor.mu.Unlock()

		if !valid {
			return readinessStamp{}, errWakeFailed
		}

		if ready {
			return stamp, nil
		}

		if refresh {
			client := guestclient.New(actor.agentSocket())

			info, infoErr := client.Info(ctx)
			if infoErr == nil && info.DockerReady && info.BootID != "" {
				if err := actor.establishReadiness(
					ctx,
					generation,
					client,
					info.BootID,
				); err != nil &&
					ctx.Err() != nil {
					return readinessStamp{}, fmt.Errorf("refresh readiness: %w", ctx.Err())
				}
			}
		}

		select {
		case <-ctx.Done():
			return readinessStamp{}, fmt.Errorf("wait for VM readiness: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func (actor *host) auditTransition(kind audit.LifecycleKind, id idle.TransitionID, epoch idle.RuntimeEpoch,
	reason audit.LifecycleReason, outcome audit.LifecycleOutcome, duration time.Duration,
) {
	if actor.daemon.audit == nil {
		return
	}

	if err := actor.daemon.audit.AppendLifecycle(
		audit.Lifecycle{
			Host:         actor.name,
			Kind:         kind,
			Attempt:      uint64(id),
			RuntimeEpoch: uint64(epoch),
			Reason:       reason,
			Outcome:      outcome,
			Duration:     duration,
		},
	); err != nil {
		actor.logger.WarnContext(actor.ctx, "could not append lifecycle audit event")
	}
}
