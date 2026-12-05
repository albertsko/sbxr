package idle

import (
	"errors"
	"math"
	"time"
)

const (
	GuestSnapshotTTL = 3 * time.Second // GuestSnapshotTTL is the maximum age of a guest observation at a decision.
)

var (
	// ErrInvalidEvent means a lifecycle input names no defined event.
	ErrInvalidEvent = errors.New("invalid idle lifecycle event")
	// ErrInvalidState means lifecycle state violates a model precondition.
	ErrInvalidState = errors.New("invalid idle lifecycle state")
	// ErrInvalidTimestamp means a lifecycle input has no explicit timestamp.
	ErrInvalidTimestamp = errors.New("invalid idle lifecycle timestamp")
	ErrInvalidTimeout   = errors.New("invalid idle timeout") // ErrInvalidTimeout means an idle timeout is negative.
)

// NewLifecycleState returns an off lifecycle state with timeout.
func NewLifecycleState(timeout time.Duration) (LifecycleState, error) {
	if timeout < 0 {
		return LifecycleState{}, ErrInvalidTimeout
	}

	return LifecycleState{
		Lifecycle:           LifecycleOff,
		Phase:               PhaseOff,
		Reason:              ReasonNone,
		RuntimeEpoch:        0,
		LastRuntimeEpoch:    0,
		ResolverGeneration:  0,
		Host:                AdmissionSnapshot{},
		Guest:               ActivitySnapshot{},
		Timeout:             timeout,
		ConfigRevision:      0,
		QuietSince:          time.Time{},
		Deadline:            time.Time{},
		TimerEpoch:          0,
		TransitionID:        0,
		Candidate:           PrepareRequest{},
		Fence:               Fence{},
		LastWake:            AttemptResult{},
		LastSuccessfulWake:  AttemptResult{},
		WakeIntentPersisted: false,
		Suspended:           false,
	}, nil
}

// Transition applies one explicit input without performing I/O.
func Transition(state LifecycleState, input LifecycleInput) (LifecycleResult, error) {
	if state.Timeout < 0 {
		return LifecycleResult{}, ErrInvalidState
	}

	if !input.Event.IsAEvent() {
		return LifecycleResult{}, ErrInvalidEvent
	}

	if input.At.IsZero() {
		return LifecycleResult{}, ErrInvalidTimestamp
	}

	if !state.Lifecycle.IsALifecycle() ||
		!state.Phase.IsAPhase() ||
		!state.Reason.IsAReason() {
		return LifecycleResult{}, ErrInvalidState
	}

	switch input.Event {
	case EventRuntimeReady:
		return runtimeReady(state, input)
	case EventRuntimeOff:
		return runtimeOff(state, input), nil
	case EventHostSnapshot:
		return hostSnapshot(state, input), nil
	case EventGuestSnapshot:
		return guestSnapshot(state, input), nil
	case EventTimeoutChanged:
		return timeoutChanged(state, input)
	case EventTimerFired:
		return timerFired(state, input), nil
	case EventContinuity:
		return continuityChanged(state, input), nil
	case EventFencePrepared:
		return fencePrepared(state, input), nil
	case EventStopIntentPersisted:
		return stopIntentPersisted(state, input), nil
	case EventStopFinished:
		return stopFinished(state, input), nil
	case EventWakeStarted:
		return wakeStarted(state, input), nil
	case EventWakeFinished:
		return wakeFinished(state, input), nil
	case EventWakeIntentPersisted:
		return wakeIntentPersisted(state, input), nil
	case EventStopAbortFinished:
		return stopAbortFinished(state, input), nil
	}

	return LifecycleResult{}, ErrInvalidEvent
}

// Status returns a cached value snapshot without performing I/O.
func (state LifecycleState) Status() StatusSnapshot {
	counts, countsComplete := addActivityCounts(state.Host.Counts, state.Guest.Counts)

	status := StatusSnapshot{
		Lifecycle:          state.Lifecycle,
		Phase:              state.Phase,
		Reason:             state.Reason,
		RuntimeEpoch:       state.RuntimeEpoch,
		Counts:             counts,
		QuietSince:         time.Time{},
		Deadline:           time.Time{},
		LastWakeAt:         time.Time{},
		LastWakeDuration:   0,
		LastWakeOutcome:    state.LastWake.Outcome,
		LastWakeTransition: state.LastWake.TransitionID,
	}
	if state.Phase == PhaseCountdown {
		status.QuietSince = state.QuietSince
		status.Deadline = state.Deadline
	}

	if !countsComplete {
		status.Phase = PhaseUnknown
		status.Reason = ReasonCounterOverflow
	}

	if state.LastSuccessfulWake.Outcome == AttemptOutcomeReady &&
		!state.LastSuccessfulWake.StartedAt.IsZero() &&
		!state.LastSuccessfulWake.FinishedAt.Before(state.LastSuccessfulWake.StartedAt) {
		status.LastWakeAt = state.LastSuccessfulWake.FinishedAt.UTC()
		status.LastWakeDuration = state.LastSuccessfulWake.FinishedAt.Sub(state.LastSuccessfulWake.StartedAt)
	}

	return status
}

func runtimeReady(state LifecycleState, input LifecycleInput) (LifecycleResult, error) {
	if input.RuntimeEpoch == 0 {
		return LifecycleResult{}, ErrInvalidState
	}

	if state.Lifecycle != LifecycleOff ||
		input.RuntimeEpoch <= state.LastRuntimeEpoch ||
		input.ConfigRevision < state.ConfigRevision ||
		input.TransitionID != state.TransitionID ||
		(input.TransitionID == 0 && state.LastRuntimeEpoch != 0) ||
		(state.TransitionID != 0 && !state.WakeIntentPersisted) {
		return result(state, EffectNone), nil
	}

	state.Lifecycle = LifecycleRunning
	state.RuntimeEpoch = input.RuntimeEpoch
	state.LastRuntimeEpoch = input.RuntimeEpoch
	state.ConfigRevision = input.ConfigRevision
	state.Host = normalizeHostSnapshot(input.Host, input.RuntimeEpoch)
	state.Guest = ActivitySnapshot{}
	state.WakeIntentPersisted = false
	state.Suspended = false
	clearProof(&state)

	if state.Timeout == 0 {
		state.Phase = PhaseDisabled
		state.Reason = ReasonNone
	} else {
		state.Phase = PhaseUnknown
		state.Reason = ReasonGuestUnavailable
	}

	return result(state, EffectNone), nil
}

func runtimeOff(state LifecycleState, input LifecycleInput) LifecycleResult {
	if state.Lifecycle == LifecycleWaking {
		if input.TransitionID == 0 ||
			input.TransitionID != state.TransitionID ||
			state.LastWake.TransitionID != state.TransitionID ||
			!wakeNeedsReconciliation(state) ||
			(input.RuntimeEpoch != 0 && input.RuntimeEpoch <= state.LastRuntimeEpoch) {
			return result(state, EffectNone)
		}

		if input.RuntimeEpoch > state.LastRuntimeEpoch {
			state.LastRuntimeEpoch = input.RuntimeEpoch
		}

		return markRuntimeOff(state)
	}

	if state.Lifecycle != LifecycleRunning && state.Lifecycle != LifecycleStopping {
		return result(state, EffectNone)
	}

	if input.RuntimeEpoch == 0 || input.RuntimeEpoch != state.RuntimeEpoch {
		return result(state, EffectNone)
	}

	if state.Lifecycle == LifecycleStopping &&
		input.TransitionID != stopTransitionID(state) {
		return result(state, EffectNone)
	}

	return markRuntimeOff(state)
}

func markRuntimeOff(state LifecycleState) LifecycleResult {
	if state.RuntimeEpoch > state.LastRuntimeEpoch {
		state.LastRuntimeEpoch = state.RuntimeEpoch
	}

	state.Lifecycle = LifecycleOff
	state.Phase = PhaseOff
	state.Reason = ReasonNone
	state.RuntimeEpoch = 0
	state.Host = AdmissionSnapshot{}
	state.Guest = ActivitySnapshot{}
	state.QuietSince = time.Time{}
	state.Deadline = time.Time{}
	state.Candidate = PrepareRequest{}
	state.Fence = Fence{}
	state.WakeIntentPersisted = false
	state.Suspended = false
	advanceTimerEpoch(&state)

	return result(state, EffectNone)
}

func hostSnapshot(state LifecycleState, input LifecycleInput) LifecycleResult {
	if state.Lifecycle != LifecycleRunning {
		return result(state, EffectNone)
	}

	if !input.Host.Reason.IsAReason() {
		invalidateProof(&state, ReasonHostIncomplete)

		return result(state, EffectNone)
	}

	if input.Host.RuntimeEpoch != state.RuntimeEpoch {
		if input.Host.RuntimeEpoch < state.RuntimeEpoch {
			return result(state, EffectNone)
		}

		invalidateProof(&state, ReasonIdentityMismatch)

		return result(state, EffectNone)
	}

	if input.Host.Sequence < state.Host.Sequence {
		invalidateProof(&state, ReasonSequenceRegression)

		return result(state, EffectNone)
	}

	if input.Host.Sequence == state.Host.Sequence && input.Host.Counts != state.Host.Counts {
		invalidateProof(&state, ReasonSequenceRegression)

		return result(state, EffectNone)
	}

	changed := input.Host.Sequence != state.Host.Sequence
	state.Host = input.Host

	return evaluateQuiet(state, input.At, changed)
}

func guestSnapshot(state LifecycleState, input LifecycleInput) LifecycleResult {
	if state.Lifecycle != LifecycleRunning {
		return result(state, EffectNone)
	}

	if input.Guest.RuntimeEpoch != state.RuntimeEpoch {
		if input.Guest.RuntimeEpoch < state.RuntimeEpoch {
			return result(state, EffectNone)
		}

		invalidateProof(&state, ReasonIdentityMismatch)

		return result(state, EffectNone)
	}

	if input.Guest.BootID == "" || input.Guest.ObserverEpoch == 0 {
		invalidateProof(&state, ReasonIdentityMismatch)

		return result(state, EffectNone)
	}

	if !input.Guest.Reason.IsAReason() {
		invalidateProof(&state, ReasonGuestIncomplete)

		return result(state, EffectNone)
	}

	current := state.Guest
	if current.ObserverEpoch != 0 {
		if input.Guest.BootID != current.BootID {
			invalidateProof(&state, ReasonIdentityMismatch)

			return result(state, EffectNone)
		}

		if input.Guest.ObserverEpoch < current.ObserverEpoch {
			return result(state, EffectNone)
		}

		if input.Guest.ObserverEpoch == current.ObserverEpoch &&
			input.Guest.Sequence < current.Sequence {
			invalidateProof(&state, ReasonSequenceRegression)

			return result(state, EffectNone)
		}

		if input.Guest.ObserverEpoch == current.ObserverEpoch &&
			input.Guest.Sequence == current.Sequence &&
			input.Guest.Counts != current.Counts {
			invalidateProof(&state, ReasonSequenceRegression)

			return result(state, EffectNone)
		}
	}

	changed := input.Guest.ObserverEpoch != current.ObserverEpoch ||
		input.Guest.Sequence != current.Sequence
	input.Guest.ReceivedAt = input.At
	state.Guest = input.Guest

	return evaluateQuiet(state, input.At, changed)
}

func timeoutChanged(state LifecycleState, input LifecycleInput) (LifecycleResult, error) {
	if input.ConfigRevision <= state.ConfigRevision {
		return result(state, EffectNone), nil
	}

	if input.Timeout < 0 {
		return LifecycleResult{}, ErrInvalidTimeout
	}

	wasDisabled := state.Timeout == 0
	state.Timeout = input.Timeout
	state.ConfigRevision = input.ConfigRevision

	if state.Lifecycle == LifecycleStopping && state.Candidate.TransitionID != 0 {
		if state.Reason != ReasonNotReady {
			return result(state, EffectNone), nil
		}

		state.Phase = PhaseUnknown
		state.Reason = ReasonConfigChanged

		return LifecycleResult{
			State:   state,
			Effect:  EffectAbortIdleStop,
			Prepare: state.Candidate,
			Fence:   state.Fence,
		}, nil
	}

	if state.Lifecycle != LifecycleRunning {
		return result(state, EffectNone), nil
	}

	state.Candidate = PrepareRequest{}
	state.Fence = Fence{}
	advanceTimerEpoch(&state)

	if input.Timeout == 0 {
		state.Phase = PhaseDisabled
		state.Reason = ReasonNone
		state.QuietSince = time.Time{}
		state.Deadline = time.Time{}

		return result(state, EffectNone), nil
	}

	if wasDisabled {
		state.QuietSince = time.Time{}
		state.Deadline = time.Time{}

		return evaluateQuiet(state, input.At, true), nil
	}

	next := evaluateQuiet(state, input.At, false)
	if next.State.Phase != PhaseCountdown || input.At.Before(next.State.Deadline) {
		return next, nil
	}

	return prepareStop(next.State), nil
}

func timerFired(state LifecycleState, input LifecycleInput) LifecycleResult {
	if input.TimerEpoch != state.TimerEpoch ||
		state.Lifecycle != LifecycleRunning ||
		state.Phase != PhaseCountdown ||
		state.Candidate.TransitionID != 0 {
		return result(state, EffectNone)
	}

	next := evaluateQuiet(state, input.At, false)
	if next.State.Phase != PhaseCountdown || input.At.Before(next.State.Deadline) {
		return next
	}

	return prepareStop(next.State)
}

func continuityChanged(state LifecycleState, input LifecycleInput) LifecycleResult {
	event := input.Continuity
	if event.At.IsZero() {
		event.At = input.At
	}

	if event.Kind == ContinuityResolverChanged {
		if event.ResolverGeneration <= state.ResolverGeneration {
			return result(state, EffectNone)
		}

		state.ResolverGeneration = event.ResolverGeneration

		return result(state, EffectNone)
	}

	if event.ResolverGeneration > state.ResolverGeneration {
		state.ResolverGeneration = event.ResolverGeneration
	}

	if state.Lifecycle != LifecycleRunning {
		return result(state, EffectNone)
	}

	if !event.Kind.IsAContinuityKind() {
		invalidateProof(&state, ReasonContinuityGap)

		return result(state, EffectNone)
	}

	switch event.Kind {
	case ContinuitySuspend:
		state.Suspended = true
		invalidateProof(&state, ReasonSuspended)
	case ContinuityResume:
		state.Suspended = false
		invalidateProof(&state, ReasonContinuityGap)
	case ContinuityGap, ContinuityCoverageLost:
		invalidateProof(&state, ReasonContinuityGap)
	case ContinuityResolverChanged:
		return result(state, EffectNone)
	}

	return result(state, EffectNone)
}

func fencePrepared(state LifecycleState, input LifecycleInput) LifecycleResult {
	candidate := state.Candidate
	if state.Lifecycle != LifecycleRunning ||
		candidate.TransitionID == 0 ||
		input.TransitionID == 0 ||
		input.TransitionID != candidate.TransitionID {
		if state.Lifecycle == LifecycleStopping &&
			input.TransitionID == stopTransitionID(state) {
			return result(state, EffectNone)
		}

		if input.Fence.Token != "" {
			return LifecycleResult{
				State:   state,
				Effect:  EffectAbortIdleStop,
				Prepare: PrepareRequest{},
				Fence:   input.Fence,
			}
		}

		return result(state, EffectNone)
	}

	if !input.Succeeded || !validFence(state, input) {
		reason := input.Reason
		if reason == ReasonNone || reason == ReasonNotReady || !reason.IsAReason() {
			reason = ReasonFenceRejected
		}

		state.QuietSince = time.Time{}
		state.Deadline = time.Time{}
		state.Phase = PhaseUnknown

		state.Reason = reason
		if input.Fence.Token == "" {
			state.Candidate = PrepareRequest{}
			state.Fence = Fence{}
			advanceTimerEpoch(&state)

			return result(state, EffectNone)
		}

		state.Lifecycle = LifecycleStopping

		state.Fence = input.Fence
		if validAbortHost(input.Host, candidate) {
			state.Host = input.Host
		} else {
			state.Host.Complete = false
			state.Host.Reason = ReasonHostIncomplete
		}

		state.Host.Accepting = false

		advanceTimerEpoch(&state)

		return LifecycleResult{
			State:   state,
			Effect:  EffectAbortIdleStop,
			Prepare: PrepareRequest{},
			Fence:   input.Fence,
		}
	}

	state.Host = input.Host
	state.Lifecycle = LifecycleStopping
	state.Phase = PhaseUnknown
	state.Reason = ReasonNotReady
	state.Fence = input.Fence
	state.QuietSince = time.Time{}
	state.Deadline = time.Time{}
	advanceTimerEpoch(&state)

	return LifecycleResult{
		State:   state,
		Effect:  EffectPersistIdleStop,
		Prepare: PrepareRequest{},
		Fence:   input.Fence,
	}
}

func stopIntentPersisted(state LifecycleState, input LifecycleInput) LifecycleResult {
	if state.Lifecycle != LifecycleStopping ||
		state.Reason != ReasonNotReady ||
		input.TransitionID == 0 ||
		input.TransitionID != state.Fence.TransitionID ||
		input.TransitionID != state.Candidate.TransitionID {
		return result(state, EffectNone)
	}

	if input.Succeeded {
		state.Candidate = PrepareRequest{}

		return LifecycleResult{
			State:   state,
			Effect:  EffectCommitIdleStop,
			Prepare: PrepareRequest{},
			Fence:   state.Fence,
		}
	}

	fence := state.Fence
	state.Phase = PhaseUnknown
	state.Reason = ReasonStopFailed

	return LifecycleResult{
		State:   state,
		Effect:  EffectAbortIdleStop,
		Prepare: PrepareRequest{},
		Fence:   fence,
	}
}

func stopAbortFinished(state LifecycleState, input LifecycleInput) LifecycleResult {
	if state.Lifecycle != LifecycleStopping ||
		state.Candidate.TransitionID == 0 ||
		state.Reason == ReasonNotReady ||
		input.TransitionID == 0 ||
		input.TransitionID != state.Candidate.TransitionID {
		return result(state, EffectNone)
	}

	if !input.Succeeded || !validReopenedHost(input.Host, state.RuntimeEpoch) {
		state.Phase = PhaseUnknown
		state.Reason = ReasonStopFailed

		return result(state, EffectReconcileStop)
	}

	reason := state.Reason
	if reason == ReasonNone || reason == ReasonNotReady || !reason.IsAReason() {
		reason = ReasonStopFailed
	}

	state.Lifecycle = LifecycleRunning
	state.Phase = PhaseUnknown
	state.Reason = reason
	state.Host = input.Host
	state.Candidate = PrepareRequest{}
	state.Fence = Fence{}
	advanceTimerEpoch(&state)

	if state.Timeout == 0 {
		state.Phase = PhaseDisabled
		state.Reason = ReasonNone
	}

	return result(state, EffectNone)
}

func stopFinished(state LifecycleState, input LifecycleInput) LifecycleResult {
	if state.Lifecycle != LifecycleStopping ||
		state.Candidate.TransitionID != 0 ||
		input.TransitionID == 0 ||
		input.TransitionID != state.Fence.TransitionID {
		return result(state, EffectNone)
	}

	if input.Succeeded {
		return runtimeOff(state, LifecycleInput{
			Event:          EventRuntimeOff,
			At:             input.At,
			TransitionID:   input.TransitionID,
			RuntimeEpoch:   state.RuntimeEpoch,
			Host:           AdmissionSnapshot{},
			Guest:          ActivitySnapshot{},
			Timeout:        0,
			ConfigRevision: 0,
			TimerEpoch:     0,
			Continuity:     ContinuityEvent{},
			Fence:          Fence{},
			Succeeded:      true,
			Reason:         ReasonNone,
			Attempt:        AttemptResult{},
		})
	}

	state.Phase = PhaseUnknown
	state.Reason = ReasonStopFailed

	return result(state, EffectReconcileStop)
}

func stopTransitionID(state LifecycleState) TransitionID {
	if state.Candidate.TransitionID != 0 {
		return state.Candidate.TransitionID
	}

	return state.Fence.TransitionID
}

func wakeStarted(state LifecycleState, input LifecycleInput) LifecycleResult {
	if state.Lifecycle != LifecycleOff ||
		input.Attempt.TransitionID == 0 ||
		input.Attempt.TransitionID <= state.TransitionID {
		return result(state, EffectNone)
	}

	input.Attempt.Outcome = AttemptOutcomeNone
	input.Attempt.Reason = ReasonNone

	input.Attempt.FinishedAt = time.Time{}
	if input.Attempt.StartedAt.IsZero() {
		input.Attempt.StartedAt = input.At
	}

	state.Lifecycle = LifecycleWaking
	state.Phase = PhaseOff
	state.Reason = ReasonNone
	state.TransitionID = input.Attempt.TransitionID
	state.LastWake = input.Attempt
	state.WakeIntentPersisted = false

	return result(state, EffectPersistWake)
}

func wakeIntentPersisted(state LifecycleState, input LifecycleInput) LifecycleResult {
	if state.Lifecycle != LifecycleWaking ||
		input.TransitionID == 0 ||
		input.TransitionID != state.TransitionID ||
		state.WakeIntentPersisted {
		return result(state, EffectNone)
	}

	if input.Succeeded {
		state.WakeIntentPersisted = true

		return result(state, EffectStartWake)
	}

	attempt := state.LastWake
	attempt.Outcome = AttemptOutcomeFailed
	attempt.Reason = ReasonWakeFailed
	attempt.FinishedAt = input.At
	state.Lifecycle = LifecycleOff
	state.Phase = PhaseOff
	state.Reason = ReasonWakeFailed
	state.LastWake = attempt

	return result(state, EffectNone)
}

func wakeFinished(state LifecycleState, input LifecycleInput) LifecycleResult {
	if state.Lifecycle != LifecycleWaking ||
		!state.WakeIntentPersisted ||
		input.Attempt.TransitionID == 0 ||
		input.Attempt.TransitionID != state.TransitionID {
		return result(state, EffectNone)
	}

	if state.LastWake.TransitionID == input.Attempt.TransitionID &&
		(state.LastWake.Outcome == AttemptOutcomeFailed ||
			state.LastWake.Outcome == AttemptOutcomeTimedOut) {
		return result(state, EffectNone)
	}

	input.Attempt = normalizeAttemptResult(input.Attempt)

	if input.Attempt.Outcome != AttemptOutcomeReady {
		state.LastWake = input.Attempt
		state.Phase = PhaseUnknown
		state.Reason = wakeReason(input.Attempt)

		return result(state, EffectReconcileWake)
	}

	if input.RuntimeEpoch == 0 || input.RuntimeEpoch <= state.LastRuntimeEpoch {
		state.Phase = PhaseUnknown
		state.Reason = ReasonIdentityMismatch

		return result(state, EffectReconcileWake)
	}

	if input.ConfigRevision != state.ConfigRevision {
		state.Phase = PhaseUnknown
		state.Reason = ReasonConfigChanged

		return result(state, EffectReconcileWake)
	}

	if reason := wakeHostReason(input.Host, input.RuntimeEpoch); reason != ReasonNone {
		state.Phase = PhaseUnknown
		state.Reason = reason

		return result(state, EffectReconcileWake)
	}

	state.LastWake = input.Attempt
	state.Lifecycle = LifecycleRunning
	state.Phase = PhaseUnknown
	state.Reason = ReasonGuestUnavailable
	state.RuntimeEpoch = input.RuntimeEpoch
	state.LastRuntimeEpoch = input.RuntimeEpoch
	state.Host = input.Host
	state.Guest = ActivitySnapshot{}
	state.Suspended = false
	state.LastSuccessfulWake = input.Attempt
	state.WakeIntentPersisted = false
	clearProof(&state)

	if state.Timeout == 0 {
		state.Phase = PhaseDisabled
		state.Reason = ReasonNone
	}

	return result(state, EffectNone)
}

func evaluateQuiet(state LifecycleState, at time.Time, reset bool) LifecycleResult {
	if state.Lifecycle != LifecycleRunning {
		return result(state, EffectNone)
	}

	if state.Timeout == 0 {
		state.Phase = PhaseDisabled
		state.Reason = ReasonNone
		state.QuietSince = time.Time{}
		state.Deadline = time.Time{}

		return result(state, EffectNone)
	}

	if state.Suspended {
		invalidateProof(&state, ReasonSuspended)

		return result(state, EffectNone)
	}

	if !state.Host.Complete || state.Host.Reason != ReasonNone {
		reason := state.Host.Reason
		if reason == ReasonNone {
			reason = ReasonHostIncomplete
		}

		invalidateProof(&state, reason)

		return result(state, EffectNone)
	}

	if !state.Guest.Complete || state.Guest.Reason != ReasonNone {
		reason := state.Guest.Reason
		if reason == ReasonNone {
			reason = ReasonGuestIncomplete
		}

		invalidateProof(&state, reason)

		return result(state, EffectNone)
	}

	if !guestSnapshotFresh(state.Guest, at) {
		invalidateProof(&state, ReasonGuestStale)

		return result(state, EffectNone)
	}

	if !state.Host.Accepting {
		invalidateProof(&state, ReasonNotReady)

		return result(state, EffectNone)
	}

	if !state.Host.Counts.Empty() || !state.Guest.Counts.Empty() {
		state.Phase = PhaseBusy
		state.Reason = ReasonNone
		state.QuietSince = time.Time{}
		state.Deadline = time.Time{}
		state.Candidate = PrepareRequest{}
		state.Fence = Fence{}
		advanceTimerEpoch(&state)

		return result(state, EffectNone)
	}

	if !reset && state.Phase == PhaseCountdown && !state.QuietSince.IsZero() {
		state.Deadline = state.QuietSince.Add(state.Timeout)

		return result(state, EffectNone)
	}

	state.Phase = PhaseCountdown
	state.Reason = ReasonNone
	state.QuietSince = at
	state.Deadline = at.Add(state.Timeout)
	state.Candidate = PrepareRequest{}
	state.Fence = Fence{}
	advanceTimerEpoch(&state)

	return result(state, EffectNone)
}

func prepareStop(state LifecycleState) LifecycleResult {
	if state.TransitionID == TransitionID(math.MaxUint64) {
		invalidateProof(&state, ReasonCounterOverflow)

		return result(state, EffectNone)
	}

	state.TransitionID++
	state.Candidate = PrepareRequest{
		TransitionID:   state.TransitionID,
		RuntimeEpoch:   state.RuntimeEpoch,
		BootID:         state.Guest.BootID,
		ObserverEpoch:  state.Guest.ObserverEpoch,
		GuestSequence:  state.Guest.Sequence,
		HostSequence:   state.Host.Sequence,
		ConfigRevision: state.ConfigRevision,
	}
	advanceTimerEpoch(&state)

	return LifecycleResult{
		State:   state,
		Effect:  EffectPrepareIdleStop,
		Prepare: state.Candidate,
		Fence:   Fence{},
	}
}

func validFence(state LifecycleState, input LifecycleInput) bool {
	candidate := state.Candidate
	fence := input.Fence

	return fence.Token != "" &&
		fence.TransitionID == candidate.TransitionID &&
		fence.RuntimeEpoch == candidate.RuntimeEpoch &&
		fence.BootID == candidate.BootID &&
		fence.ObserverEpoch == candidate.ObserverEpoch &&
		fence.GuestSequence == candidate.GuestSequence &&
		fence.Deadline.After(input.At) &&
		input.Host.RuntimeEpoch == candidate.RuntimeEpoch &&
		input.Host.Sequence == candidate.HostSequence &&
		input.Host.Counts.Empty() &&
		input.Host.Complete &&
		input.Host.Reason == ReasonNone &&
		!input.Host.Accepting &&
		state.ConfigRevision == candidate.ConfigRevision &&
		guestSnapshotFresh(state.Guest, input.At)
}

func validAbortHost(snapshot AdmissionSnapshot, candidate PrepareRequest) bool {
	return snapshot.RuntimeEpoch == candidate.RuntimeEpoch &&
		snapshot.Sequence == candidate.HostSequence &&
		snapshot.Reason.IsAReason() &&
		((snapshot.Complete && snapshot.Reason == ReasonNone) ||
			(!snapshot.Complete && snapshot.Reason != ReasonNone))
}

func validReopenedHost(snapshot AdmissionSnapshot, runtime RuntimeEpoch) bool {
	return snapshot.RuntimeEpoch == runtime &&
		snapshot.Accepting &&
		snapshot.Reason.IsAReason() &&
		((snapshot.Complete && snapshot.Reason == ReasonNone) ||
			(!snapshot.Complete && snapshot.Reason != ReasonNone))
}

func guestSnapshotFresh(snapshot ActivitySnapshot, at time.Time) bool {
	if snapshot.ReceivedAt.IsZero() || at.Before(snapshot.ReceivedAt) {
		return false
	}

	return at.Sub(snapshot.ReceivedAt) <= GuestSnapshotTTL
}

func invalidateProof(state *LifecycleState, reason Reason) {
	state.Phase = PhaseUnknown
	state.Reason = reason
	state.QuietSince = time.Time{}
	state.Deadline = time.Time{}
	state.Candidate = PrepareRequest{}
	state.Fence = Fence{}
	advanceTimerEpoch(state)
}

func clearProof(state *LifecycleState) {
	state.QuietSince = time.Time{}
	state.Deadline = time.Time{}
	state.Candidate = PrepareRequest{}
	state.Fence = Fence{}
	advanceTimerEpoch(state)
}

func advanceTimerEpoch(state *LifecycleState) {
	if state.TimerEpoch == TimerEpoch(math.MaxUint64) {
		state.Phase = PhaseUnknown
		state.Reason = ReasonCounterOverflow

		return
	}

	state.TimerEpoch++
}

func wakeReason(attempt AttemptResult) Reason {
	if attempt.Reason != ReasonNone {
		return attempt.Reason
	}

	if attempt.Outcome == AttemptOutcomeTimedOut {
		return ReasonWakeTimeout
	}

	return ReasonWakeFailed
}

func wakeNeedsReconciliation(state LifecycleState) bool {
	if state.LastWake.Outcome == AttemptOutcomeFailed ||
		state.LastWake.Outcome == AttemptOutcomeTimedOut {
		return true
	}

	return state.Phase == PhaseUnknown && state.Reason != ReasonNone
}

func normalizeAttemptResult(attempt AttemptResult) AttemptResult {
	if !attempt.Outcome.IsAAttemptOutcome() || attempt.Outcome == AttemptOutcomeNone {
		attempt.Outcome = AttemptOutcomeFailed
		attempt.Reason = ReasonWakeFailed

		return attempt
	}

	if attempt.Outcome == AttemptOutcomeReady {
		attempt.Reason = ReasonNone

		return attempt
	}

	if !attempt.Reason.IsAReason() || attempt.Reason == ReasonNone {
		attempt.Reason = wakeReason(attempt)
	}

	return attempt
}

func wakeHostReason(snapshot AdmissionSnapshot, runtime RuntimeEpoch) Reason {
	if snapshot.RuntimeEpoch != runtime {
		return ReasonIdentityMismatch
	}

	if !snapshot.Reason.IsAReason() {
		return ReasonHostIncomplete
	}

	if !snapshot.Complete {
		if snapshot.Reason == ReasonNone {
			return ReasonHostIncomplete
		}

		return snapshot.Reason
	}

	if snapshot.Reason != ReasonNone {
		return snapshot.Reason
	}

	if !snapshot.Accepting {
		return ReasonNotReady
	}

	return ReasonNone
}

func normalizeHostSnapshot(snapshot AdmissionSnapshot, runtime RuntimeEpoch) AdmissionSnapshot {
	if snapshot.RuntimeEpoch == runtime && snapshot.Reason.IsAReason() {
		return snapshot
	}

	return AdmissionSnapshot{
		RuntimeEpoch: runtime,
		Sequence:     0,
		Counts:       ActivityCounts{},
		Accepting:    false,
		Complete:     false,
		Reason:       ReasonHostIncomplete,
	}
}

func addActivityCounts(left, right ActivityCounts) (ActivityCounts, bool) {
	var total ActivityCounts

	complete := true

	for _, kind := range KindValues() {
		leftCount, _ := left.Count(kind)
		rightCount, _ := right.Count(kind)

		sum := uint64(leftCount) + uint64(rightCount)
		if sum > math.MaxUint32 {
			sum = math.MaxUint32
			complete = false
		}

		count := activityCountPointer(&total, kind)
		*count = uint32(sum)
	}

	return total, complete
}

func result(state LifecycleState, effect Effect) LifecycleResult {
	return LifecycleResult{
		State:   state,
		Effect:  effect,
		Prepare: PrepareRequest{},
		Fence:   Fence{},
	}
}
