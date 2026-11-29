package idle_test

import (
	"errors"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/idle"
)

func TestLifecycleQuietCountdownAndReload(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 10*time.Second, start)

	if state.Phase != idle.PhaseCountdown {
		t.Fatalf("phase = %s, want countdown", state.Phase)
	}

	if !state.QuietSince.Equal(start) {
		t.Fatalf("quiet since = %s, want %s", state.QuietSince, start)
	}

	if want := start.Add(10 * time.Second); !state.Deadline.Equal(want) {
		t.Fatalf("deadline = %s, want %s", state.Deadline, want)
	}

	state = applyLifecycle(t, state, lifecycleInput(idle.EventTimeoutChanged, start.Add(time.Second), func(input *idle.LifecycleInput) {
		input.Timeout = 20 * time.Second
		input.ConfigRevision = 2
	})).State

	if !state.QuietSince.Equal(start) {
		t.Fatalf("quiet since after reload = %s, want %s", state.QuietSince, start)
	}

	if want := start.Add(20 * time.Second); !state.Deadline.Equal(want) {
		t.Fatalf("deadline after reload = %s, want %s", state.Deadline, want)
	}

	result := applyLifecycle(t, state, lifecycleInput(idle.EventTimeoutChanged, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
		input.Timeout = time.Second
		input.ConfigRevision = 3
	}))
	if result.Effect != idle.EffectPrepareIdleStop {
		t.Fatalf("shortened timeout effect = %s, want prepare idle stop", result.Effect)
	}
}

func TestLifecycleDisableAndReenableStartsFreshInterval(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 10*time.Second, start)

	state = applyLifecycle(t, state, lifecycleInput(idle.EventTimeoutChanged, start.Add(time.Second), func(input *idle.LifecycleInput) {
		input.Timeout = 0
		input.ConfigRevision = 2
	})).State
	if state.Phase != idle.PhaseDisabled {
		t.Fatalf("disabled phase = %s, want disabled", state.Phase)
	}

	reenabledAt := start.Add(2 * time.Second)
	state = applyLifecycle(t, state, lifecycleInput(idle.EventTimeoutChanged, reenabledAt, func(input *idle.LifecycleInput) {
		input.Timeout = 5 * time.Second
		input.ConfigRevision = 3
	})).State

	if state.Phase != idle.PhaseCountdown {
		t.Fatalf("re-enabled phase = %s, want countdown", state.Phase)
	}

	if !state.QuietSince.Equal(reenabledAt) {
		t.Fatalf("re-enabled quiet since = %s, want %s", state.QuietSince, reenabledAt)
	}
}

func TestLifecycleShortHostActivityResetsQuietProof(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 10*time.Second, start)

	host := state.Host
	host.Sequence += 2
	at := start.Add(time.Second)
	state = applyLifecycle(t, state, lifecycleInput(idle.EventHostSnapshot, at, func(input *idle.LifecycleInput) {
		input.Host = host
	})).State

	if state.Phase != idle.PhaseCountdown {
		t.Fatalf("phase = %s, want countdown", state.Phase)
	}

	if !state.QuietSince.Equal(at) {
		t.Fatalf("quiet since = %s, want %s", state.QuietSince, at)
	}
}

func TestLifecycleGuestEpochAndSequenceRules(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 10*time.Second, start)

	newer := state.Guest
	newer.Sequence = 2
	newerAt := start.Add(time.Second)
	state = applyLifecycle(t, state, lifecycleInput(idle.EventGuestSnapshot, newerAt, func(input *idle.LifecycleInput) {
		input.Guest = newer
	})).State

	regressed := newer
	regressed.Sequence = 1

	state = applyLifecycle(t, state, lifecycleInput(idle.EventGuestSnapshot, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
		input.Guest = regressed
	})).State
	if state.Phase != idle.PhaseUnknown || state.Reason != idle.ReasonSequenceRegression {
		t.Fatalf("regressed state = %s/%s, want unknown/sequence_regression", state.Phase, state.Reason)
	}

	freshObserver := newer
	freshObserver.ObserverEpoch = 2
	freshObserver.Sequence = 0
	freshAt := start.Add(3 * time.Second)

	state = applyLifecycle(t, state, lifecycleInput(idle.EventGuestSnapshot, freshAt, func(input *idle.LifecycleInput) {
		input.Guest = freshObserver
	})).State
	if state.Phase != idle.PhaseCountdown || !state.QuietSince.Equal(freshAt) {
		t.Fatalf("fresh observer state = %s at %s, want countdown at %s", state.Phase, state.QuietSince, freshAt)
	}

	before := state
	oldObserver := freshObserver
	oldObserver.ObserverEpoch = 1
	oldObserver.Sequence = 100

	state = applyLifecycle(t, state, lifecycleInput(idle.EventGuestSnapshot, start.Add(4*time.Second), func(input *idle.LifecycleInput) {
		input.Guest = oldObserver
	})).State
	if state != before {
		t.Fatalf("old observer changed state: got %+v, want %+v", state, before)
	}
}

func TestLifecycleUnknownRecoveryNeedsFullInterval(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 10*time.Second, start)

	incomplete := state.Guest
	incomplete.Complete = false
	incomplete.Reason = idle.ReasonGuestIncomplete

	state = applyLifecycle(t, state, lifecycleInput(idle.EventGuestSnapshot, start.Add(time.Second), func(input *idle.LifecycleInput) {
		input.Guest = incomplete
	})).State
	if state.Phase != idle.PhaseUnknown {
		t.Fatalf("incomplete phase = %s, want unknown", state.Phase)
	}

	recoveredAt := start.Add(2 * time.Second)
	recovered := incomplete
	recovered.Complete = true
	recovered.Reason = idle.ReasonNone
	state = applyLifecycle(t, state, lifecycleInput(idle.EventGuestSnapshot, recoveredAt, func(input *idle.LifecycleInput) {
		input.Guest = recovered
	})).State

	if state.Phase != idle.PhaseCountdown {
		t.Fatalf("recovered phase = %s, want countdown", state.Phase)
	}

	if !state.QuietSince.Equal(recoveredAt) {
		t.Fatalf("recovered quiet since = %s, want %s", state.QuietSince, recoveredAt)
	}
}

func TestLifecycleSuspendAndLateTimerDoNotCreditGap(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 10*time.Second, start)
	oldTimer := state.TimerEpoch

	state = applyLifecycle(t, state, lifecycleInput(idle.EventContinuity, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
		input.Continuity = idle.ContinuityEvent{
			Kind:               idle.ContinuitySuspend,
			At:                 input.At,
			ResolverGeneration: 1,
		}
	})).State
	if state.Phase != idle.PhaseUnknown || state.Reason != idle.ReasonSuspended {
		t.Fatalf("suspend state = %s/%s, want unknown/suspended", state.Phase, state.Reason)
	}

	result := applyLifecycle(t, state, lifecycleInput(idle.EventTimerFired, start.Add(12*time.Second), func(input *idle.LifecycleInput) {
		input.TimerEpoch = oldTimer
	}))
	if result.Effect != idle.EffectNone {
		t.Fatalf("late timer effect = %s, want none", result.Effect)
	}

	resumeAt := start.Add(20 * time.Second)
	state = applyLifecycle(t, result.State, lifecycleInput(idle.EventContinuity, resumeAt, func(input *idle.LifecycleInput) {
		input.Continuity = idle.ContinuityEvent{
			Kind:               idle.ContinuityResume,
			At:                 input.At,
			ResolverGeneration: 2,
		}
	})).State

	guest := state.Guest
	recoveredAt := resumeAt.Add(time.Second)

	state = applyLifecycle(t, state, lifecycleInput(idle.EventGuestSnapshot, recoveredAt, func(input *idle.LifecycleInput) {
		input.Guest = guest
	})).State
	if !state.QuietSince.Equal(recoveredAt) {
		t.Fatalf("post-resume quiet since = %s, want %s", state.QuietSince, recoveredAt)
	}
}

func TestLifecycleExpiredGuestSnapshotInvalidatesTimer(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 10*time.Second, start)

	result := applyLifecycle(t, state, lifecycleInput(idle.EventTimerFired, start.Add(4*time.Second), func(input *idle.LifecycleInput) {
		input.TimerEpoch = state.TimerEpoch
	}))
	if result.Effect != idle.EffectNone {
		t.Fatalf("stale snapshot effect = %s, want none", result.Effect)
	}

	if result.State.Phase != idle.PhaseUnknown || result.State.Reason != idle.ReasonGuestStale {
		t.Fatalf("stale snapshot state = %s/%s, want unknown/guest_stale", result.State.Phase, result.State.Reason)
	}
}

func TestLifecycleFencePersistenceAndStopFailure(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 2*time.Second, start)

	prepared := applyLifecycle(t, state, lifecycleInput(idle.EventTimerFired, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
		input.TimerEpoch = state.TimerEpoch
	}))
	if prepared.Effect != idle.EffectPrepareIdleStop {
		t.Fatalf("timer effect = %s, want prepare idle stop", prepared.Effect)
	}

	closedHost := prepared.State.Host
	closedHost.Accepting = false
	fence := idle.Fence{
		Token:         "opaque-fence",
		TransitionID:  prepared.Prepare.TransitionID,
		RuntimeEpoch:  prepared.Prepare.RuntimeEpoch,
		BootID:        prepared.Prepare.BootID,
		ObserverEpoch: prepared.Prepare.ObserverEpoch,
		GuestSequence: prepared.Prepare.GuestSequence,
		Deadline:      start.Add(3 * time.Second),
	}

	persist := applyLifecycle(t, prepared.State, lifecycleInput(idle.EventFencePrepared, start.Add(2500*time.Millisecond), func(input *idle.LifecycleInput) {
		input.Host = closedHost
		input.Fence = fence
		input.Succeeded = true
	}))
	if persist.Effect != idle.EffectPersistIdleStop || persist.State.Lifecycle != idle.LifecycleStopping {
		t.Fatalf("fence result = %s/%s, want persist/stopping", persist.Effect, persist.State.Lifecycle)
	}

	commit := applyLifecycle(t, persist.State, lifecycleInput(idle.EventStopIntentPersisted, start.Add(2600*time.Millisecond), func(input *idle.LifecycleInput) {
		input.TransitionID = fence.TransitionID
		input.Succeeded = true
	}))
	if commit.Effect != idle.EffectCommitIdleStop || commit.Fence != fence {
		t.Fatalf("persist result = %s/%+v, want commit/%+v", commit.Effect, commit.Fence, fence)
	}

	duplicate := applyLifecycle(t, commit.State, lifecycleInput(idle.EventStopIntentPersisted, start.Add(2650*time.Millisecond), func(input *idle.LifecycleInput) {
		input.TransitionID = fence.TransitionID
		input.Succeeded = true
	}))
	if duplicate.Effect != idle.EffectNone {
		t.Fatalf("duplicate persistence effect = %s, want none", duplicate.Effect)
	}

	failed := applyLifecycle(t, commit.State, lifecycleInput(idle.EventStopFinished, start.Add(2700*time.Millisecond), func(input *idle.LifecycleInput) {
		input.TransitionID = fence.TransitionID
		input.Succeeded = false
		input.Reason = idle.ReasonStopFailed
	}))
	if failed.Effect != idle.EffectReconcileStop {
		t.Fatalf("failed stop effect = %s, want reconcile stop", failed.Effect)
	}

	if failed.State.Lifecycle != idle.LifecycleStopping {
		t.Fatalf("failed stop lifecycle = %s, want stopping", failed.State.Lifecycle)
	}

	reloaded := applyLifecycle(t, failed.State, lifecycleInput(idle.EventTimeoutChanged, start.Add(2800*time.Millisecond), func(input *idle.LifecycleInput) {
		input.Timeout = 30 * time.Second
		input.ConfigRevision = 2
	}))
	if reloaded.State.Lifecycle != idle.LifecycleStopping || reloaded.State.Fence != fence {
		t.Fatal("timeout reload changed a committed stop")
	}
}

func TestLifecycleRejectsMismatchedFence(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 2*time.Second, start)
	prepared := applyLifecycle(t, state, lifecycleInput(idle.EventTimerFired, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
		input.TimerEpoch = state.TimerEpoch
	}))

	host := prepared.State.Host
	host.Accepting = false
	fence := idle.Fence{
		Token:         "wrong-observer",
		TransitionID:  prepared.Prepare.TransitionID,
		RuntimeEpoch:  prepared.Prepare.RuntimeEpoch,
		BootID:        prepared.Prepare.BootID,
		ObserverEpoch: prepared.Prepare.ObserverEpoch + 1,
		GuestSequence: prepared.Prepare.GuestSequence,
		Deadline:      start.Add(3 * time.Second),
	}
	result := applyLifecycle(t, prepared.State, lifecycleInput(idle.EventFencePrepared, start.Add(2500*time.Millisecond), func(input *idle.LifecycleInput) {
		input.Host = host
		input.Fence = fence
		input.Succeeded = true
	}))

	if result.Effect != idle.EffectAbortIdleStop {
		t.Fatalf("mismatched fence effect = %s, want abort idle stop", result.Effect)
	}

	if result.State.Lifecycle != idle.LifecycleRunning ||
		result.State.Phase != idle.PhaseUnknown ||
		result.State.Reason != idle.ReasonFenceRejected {
		t.Fatalf("mismatched fence state = %s/%s/%s", result.State.Lifecycle, result.State.Phase, result.State.Reason)
	}
}

func TestLifecyclePersistenceFailureAbortsFence(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state, fence := stoppingLifecycle(t, start)

	result := applyLifecycle(t, state, lifecycleInput(idle.EventStopIntentPersisted, start.Add(2700*time.Millisecond), func(input *idle.LifecycleInput) {
		input.TransitionID = fence.TransitionID
		input.Succeeded = false
	}))
	if result.Effect != idle.EffectAbortIdleStop || result.Fence != fence {
		t.Fatalf("persistence failure = %s/%+v, want abort/%+v", result.Effect, result.Fence, fence)
	}

	if result.State.Lifecycle != idle.LifecycleRunning || !result.State.Host.Accepting {
		t.Fatalf("persistence failure state = %s accepting=%t, want running accepting", result.State.Lifecycle, result.State.Host.Accepting)
	}
}

func TestLifecycleWakeHistoryKeepsLastSuccess(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	state, err := idle.NewLifecycleState(time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	success := idle.AttemptResult{
		TransitionID: 1,
		Outcome:      idle.AttemptOutcomeReady,
		Reason:       idle.ReasonNone,
		StartedAt:    start,
		FinishedAt:   start.Add(2 * time.Second),
	}
	state = applyLifecycle(t, state, lifecycleInput(idle.EventWakeStarted, start, func(input *idle.LifecycleInput) {
		input.Attempt = idle.AttemptResult{
			TransitionID: 1,
			Outcome:      idle.AttemptOutcomeNone,
			Reason:       idle.ReasonNone,
			StartedAt:    start,
			FinishedAt:   time.Time{},
		}
	})).State
	state = applyLifecycle(t, state, lifecycleInput(idle.EventWakeFinished, success.FinishedAt, func(input *idle.LifecycleInput) {
		input.Attempt = success
		input.RuntimeEpoch = 1
		input.Host = completeHostSnapshot(1)
	})).State
	state = applyLifecycle(t, state, lifecycleInput(idle.EventRuntimeOff, start.Add(3*time.Second), func(input *idle.LifecycleInput) {
		input.RuntimeEpoch = 1
	})).State

	failure := idle.AttemptResult{
		TransitionID: 2,
		Outcome:      idle.AttemptOutcomeFailed,
		Reason:       idle.ReasonWakeFailed,
		StartedAt:    start.Add(4 * time.Second),
		FinishedAt:   start.Add(5 * time.Second),
	}
	state = applyLifecycle(t, state, lifecycleInput(idle.EventWakeStarted, failure.StartedAt, func(input *idle.LifecycleInput) {
		input.Attempt = idle.AttemptResult{
			TransitionID: 2,
			Outcome:      idle.AttemptOutcomeNone,
			Reason:       idle.ReasonNone,
			StartedAt:    failure.StartedAt,
			FinishedAt:   time.Time{},
		}
	})).State
	state = applyLifecycle(t, state, lifecycleInput(idle.EventWakeFinished, failure.FinishedAt, func(input *idle.LifecycleInput) {
		input.Attempt = failure
	})).State

	status := state.Status()
	if status.LastWakeOutcome != idle.AttemptOutcomeFailed {
		t.Fatalf("latest wake outcome = %s, want failed", status.LastWakeOutcome)
	}

	if !status.LastWakeAt.Equal(success.FinishedAt) {
		t.Fatalf("last successful wake = %s, want %s", status.LastWakeAt, success.FinishedAt)
	}

	if status.LastWakeDuration != 2*time.Second {
		t.Fatalf("last successful duration = %s, want 2s", status.LastWakeDuration)
	}
}

func TestLifecycleRejectsInvalidInputs(t *testing.T) {
	t.Parallel()

	if _, err := idle.NewLifecycleState(-time.Second); !errors.Is(err, idle.ErrInvalidTimeout) {
		t.Fatalf("negative timeout error = %v, want invalid timeout", err)
	}

	state, err := idle.NewLifecycleState(time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if _, err := idle.Transition(state, lifecycleInput(idle.Event(255), at, nil)); !errors.Is(err, idle.ErrInvalidEvent) {
		t.Fatalf("invalid event error = %v, want invalid event", err)
	}

	if _, err := idle.Transition(state, lifecycleInput(idle.EventRuntimeOff, time.Time{}, nil)); !errors.Is(err, idle.ErrInvalidTimestamp) {
		t.Fatalf("zero timestamp error = %v, want invalid timestamp", err)
	}
}

func quietLifecycle(t *testing.T, timeout time.Duration, start time.Time) idle.LifecycleState {
	t.Helper()

	state, err := idle.NewLifecycleState(timeout)
	if err != nil {
		t.Fatal(err)
	}

	state = applyLifecycle(t, state, lifecycleInput(idle.EventRuntimeReady, start, func(input *idle.LifecycleInput) {
		input.RuntimeEpoch = 1
		input.ConfigRevision = 1
		input.Host = completeHostSnapshot(1)
	})).State
	state = applyLifecycle(t, state, lifecycleInput(idle.EventGuestSnapshot, start, func(input *idle.LifecycleInput) {
		input.Guest = completeGuestSnapshot(1)
	})).State

	return state
}

func stoppingLifecycle(t *testing.T, start time.Time) (idle.LifecycleState, idle.Fence) {
	t.Helper()

	state := quietLifecycle(t, 2*time.Second, start)
	prepared := applyLifecycle(t, state, lifecycleInput(idle.EventTimerFired, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
		input.TimerEpoch = state.TimerEpoch
	}))

	host := prepared.State.Host
	host.Accepting = false
	fence := idle.Fence{
		Token:         "opaque-fence",
		TransitionID:  prepared.Prepare.TransitionID,
		RuntimeEpoch:  prepared.Prepare.RuntimeEpoch,
		BootID:        prepared.Prepare.BootID,
		ObserverEpoch: prepared.Prepare.ObserverEpoch,
		GuestSequence: prepared.Prepare.GuestSequence,
		Deadline:      start.Add(3 * time.Second),
	}
	result := applyLifecycle(t, prepared.State, lifecycleInput(idle.EventFencePrepared, start.Add(2500*time.Millisecond), func(input *idle.LifecycleInput) {
		input.Host = host
		input.Fence = fence
		input.Succeeded = true
	}))

	return result.State, fence
}

func completeHostSnapshot(runtime idle.RuntimeEpoch) idle.AdmissionSnapshot {
	return idle.AdmissionSnapshot{
		RuntimeEpoch: runtime,
		Sequence:     0,
		Counts:       idle.ActivityCounts{},
		Accepting:    true,
		Complete:     true,
		Reason:       idle.ReasonNone,
	}
}

func completeGuestSnapshot(runtime idle.RuntimeEpoch) idle.ActivitySnapshot {
	return idle.ActivitySnapshot{
		RuntimeEpoch:  runtime,
		BootID:        "boot-1",
		ObserverEpoch: 1,
		Sequence:      0,
		Counts:        idle.ActivityCounts{},
		Complete:      true,
		Reason:        idle.ReasonNone,
		ReceivedAt:    time.Time{},
	}
}

func lifecycleInput(event idle.Event, at time.Time, change func(*idle.LifecycleInput)) idle.LifecycleInput {
	input := idle.LifecycleInput{
		Event:          event,
		At:             at,
		TransitionID:   0,
		RuntimeEpoch:   0,
		Host:           idle.AdmissionSnapshot{},
		Guest:          idle.ActivitySnapshot{},
		Timeout:        0,
		ConfigRevision: 0,
		TimerEpoch:     0,
		Continuity:     idle.ContinuityEvent{},
		Fence:          idle.Fence{},
		Succeeded:      false,
		Reason:         idle.ReasonNone,
		Attempt:        idle.AttemptResult{},
	}
	if change != nil {
		change(&input)
	}

	return input
}

func applyLifecycle(t *testing.T, state idle.LifecycleState, input idle.LifecycleInput) idle.LifecycleResult {
	t.Helper()

	result, err := idle.Transition(state, input)
	if err != nil {
		t.Fatal(err)
	}

	return result
}
