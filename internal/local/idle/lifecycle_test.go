package idle_test

import (
	"errors"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/idle"
)

const testFenceToken = "opaque-fence"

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

	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimeoutChanged, start.Add(time.Second), func(input *idle.LifecycleInput) {
			input.Timeout = 20 * time.Second
			input.ConfigRevision = 2
		}),
	).State

	if !state.QuietSince.Equal(start) {
		t.Fatalf("quiet since after reload = %s, want %s", state.QuietSince, start)
	}

	if want := start.Add(20 * time.Second); !state.Deadline.Equal(want) {
		t.Fatalf("deadline after reload = %s, want %s", state.Deadline, want)
	}

	result := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimeoutChanged, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
			input.Timeout = time.Second
			input.ConfigRevision = 3
		}),
	)
	if result.Effect != idle.EffectPrepareIdleStop {
		t.Fatalf("shortened timeout effect = %s, want prepare idle stop", result.Effect)
	}
}

func TestLifecycleIgnoresRegressedGenerations(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 10*time.Second, start)

	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimeoutChanged, start.Add(time.Second), func(input *idle.LifecycleInput) {
			input.Timeout = 20 * time.Second
			input.ConfigRevision = 3
		}),
	).State

	staleConfig := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimeoutChanged, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
			input.Timeout = time.Second
			input.ConfigRevision = 2
		}),
	)
	if staleConfig.State != state || staleConfig.Effect != idle.EffectNone {
		t.Fatal("regressed configuration revision changed the lifecycle")
	}

	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventContinuity, start.Add(3*time.Second), func(input *idle.LifecycleInput) {
			input.Continuity = idle.ContinuityEvent{
				Kind:               idle.ContinuityResolverChanged,
				At:                 input.At,
				ResolverGeneration: 2,
			}
		}),
	).State

	staleResolver := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventContinuity, start.Add(4*time.Second), func(input *idle.LifecycleInput) {
			input.Continuity = idle.ContinuityEvent{
				Kind:               idle.ContinuityResolverChanged,
				At:                 input.At,
				ResolverGeneration: 1,
			}
		}),
	)
	if staleResolver.State != state || staleResolver.Effect != idle.EffectNone {
		t.Fatal("regressed resolver generation changed the lifecycle")
	}

	suspended := applyLifecycle(
		t,
		staleResolver.State,
		lifecycleInput(idle.EventContinuity, start.Add(5*time.Second), func(input *idle.LifecycleInput) {
			input.Continuity = idle.ContinuityEvent{
				Kind:               idle.ContinuitySuspend,
				At:                 input.At,
				ResolverGeneration: 2,
			}
		}),
	)
	if !suspended.State.Suspended || suspended.State.Reason != idle.ReasonSuspended {
		t.Fatal("same-generation suspend did not invalidate quiet proof")
	}

	resumed := applyLifecycle(
		t,
		suspended.State,
		lifecycleInput(idle.EventContinuity, start.Add(6*time.Second), func(input *idle.LifecycleInput) {
			input.Continuity = idle.ContinuityEvent{
				Kind:               idle.ContinuityResume,
				At:                 input.At,
				ResolverGeneration: 2,
			}
		}),
	)
	if resumed.State.Suspended || resumed.State.Reason != idle.ReasonContinuityGap {
		t.Fatal("same-generation resume did not invalidate quiet proof")
	}
}

func TestLifecycleDisableAndReenableStartsFreshInterval(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 10*time.Second, start)

	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimeoutChanged, start.Add(time.Second), func(input *idle.LifecycleInput) {
			input.Timeout = 0
			input.ConfigRevision = 2
		}),
	).State
	if state.Phase != idle.PhaseDisabled {
		t.Fatalf("disabled phase = %s, want disabled", state.Phase)
	}

	reenabledAt := start.Add(2 * time.Second)
	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimeoutChanged, reenabledAt, func(input *idle.LifecycleInput) {
			input.Timeout = 5 * time.Second
			input.ConfigRevision = 3
		}),
	).State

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

	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventGuestSnapshot, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
			input.Guest = regressed
		}),
	).State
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

	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventGuestSnapshot, start.Add(4*time.Second), func(input *idle.LifecycleInput) {
			input.Guest = oldObserver
		}),
	).State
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

	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventGuestSnapshot, start.Add(time.Second), func(input *idle.LifecycleInput) {
			input.Guest = incomplete
		}),
	).State
	if state.Phase != idle.PhaseUnknown {
		t.Fatalf("incomplete phase = %s, want unknown", state.Phase)
	}

	recoveredAt := start.Add(2 * time.Second)
	recovered := incomplete
	recovered.Complete = true
	recovered.Reason = idle.ReasonNone
	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventGuestSnapshot, recoveredAt, func(input *idle.LifecycleInput) {
			input.Guest = recovered
		}),
	).State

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

	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventContinuity, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
			input.Continuity = idle.ContinuityEvent{
				Kind:               idle.ContinuitySuspend,
				At:                 input.At,
				ResolverGeneration: 1,
			}
		}),
	).State
	if state.Phase != idle.PhaseUnknown || state.Reason != idle.ReasonSuspended {
		t.Fatalf("suspend state = %s/%s, want unknown/suspended", state.Phase, state.Reason)
	}

	result := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimerFired, start.Add(12*time.Second), func(input *idle.LifecycleInput) {
			input.TimerEpoch = oldTimer
		}),
	)
	if result.Effect != idle.EffectNone {
		t.Fatalf("late timer effect = %s, want none", result.Effect)
	}

	resumeAt := start.Add(20 * time.Second)
	state = applyLifecycle(
		t,
		result.State,
		lifecycleInput(idle.EventContinuity, resumeAt, func(input *idle.LifecycleInput) {
			input.Continuity = idle.ContinuityEvent{
				Kind:               idle.ContinuityResume,
				At:                 input.At,
				ResolverGeneration: 2,
			}
		}),
	).State

	guest := state.Guest
	recoveredAt := resumeAt.Add(time.Second)

	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventGuestSnapshot, recoveredAt, func(input *idle.LifecycleInput) {
			input.Guest = guest
		}),
	).State
	if !state.QuietSince.Equal(recoveredAt) {
		t.Fatalf("post-resume quiet since = %s, want %s", state.QuietSince, recoveredAt)
	}
}

func TestLifecycleExpiredGuestSnapshotInvalidatesTimer(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 10*time.Second, start)

	result := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimerFired, start.Add(4*time.Second), func(input *idle.LifecycleInput) {
			input.TimerEpoch = state.TimerEpoch
		}),
	)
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

	prepared := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimerFired, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
			input.TimerEpoch = state.TimerEpoch
		}),
	)
	if prepared.Effect != idle.EffectPrepareIdleStop {
		t.Fatalf("timer effect = %s, want prepare idle stop", prepared.Effect)
	}

	closedHost := prepared.State.Host
	closedHost.Accepting = false
	fence := idle.Fence{
		Token:         testFenceToken,
		TransitionID:  prepared.Prepare.TransitionID,
		RuntimeEpoch:  prepared.Prepare.RuntimeEpoch,
		BootID:        prepared.Prepare.BootID,
		ObserverEpoch: prepared.Prepare.ObserverEpoch,
		GuestSequence: prepared.Prepare.GuestSequence,
		Deadline:      start.Add(3 * time.Second),
	}

	persist := applyLifecycle(
		t,
		prepared.State,
		lifecycleInput(idle.EventFencePrepared, start.Add(2500*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = prepared.Prepare.TransitionID
			input.Host = closedHost
			input.Fence = fence
			input.Succeeded = true
		}),
	)
	if persist.Effect != idle.EffectPersistIdleStop || persist.State.Lifecycle != idle.LifecycleStopping {
		t.Fatalf("fence result = %s/%s, want persist/stopping", persist.Effect, persist.State.Lifecycle)
	}

	duplicateFence := applyLifecycle(
		t,
		persist.State,
		lifecycleInput(idle.EventFencePrepared, start.Add(2550*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = prepared.Prepare.TransitionID
			input.Host = closedHost
			input.Fence = fence
			input.Succeeded = true
		}),
	)
	if duplicateFence.Effect != idle.EffectNone || duplicateFence.State != persist.State {
		t.Fatal("duplicate fence response changed a pending persisted stop")
	}

	differentFence := fence
	differentFence.Token = "different-token"

	duplicateFence = applyLifecycle(
		t,
		duplicateFence.State,
		lifecycleInput(idle.EventFencePrepared, start.Add(2560*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = prepared.Prepare.TransitionID
			input.Host = closedHost
			input.Fence = differentFence
			input.Succeeded = true
		}),
	)
	if duplicateFence.Effect != idle.EffectNone || duplicateFence.State != persist.State {
		t.Fatal("same-transition alternate fence changed a pending persisted stop")
	}

	reopenedHost := closedHost
	reopenedHost.Accepting = true

	prematureAbort := applyLifecycle(
		t,
		duplicateFence.State,
		lifecycleInput(idle.EventStopAbortFinished, start.Add(2575*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = fence.TransitionID
			input.Host = reopenedHost
			input.Succeeded = true
		}),
	)
	if prematureAbort.Effect != idle.EffectNone || prematureAbort.State != duplicateFence.State {
		t.Fatal("abort completion bypassed pending stop-intent persistence")
	}

	prematureStop := applyLifecycle(
		t,
		prematureAbort.State,
		lifecycleInput(idle.EventStopFinished, start.Add(2580*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = fence.TransitionID
			input.Succeeded = true
		}),
	)
	if prematureStop.Effect != idle.EffectNone || prematureStop.State != prematureAbort.State {
		t.Fatal("stop completion bypassed pending stop-intent persistence")
	}

	commit := applyLifecycle(
		t,
		prematureStop.State,
		lifecycleInput(
			idle.EventStopIntentPersisted,
			start.Add(2600*time.Millisecond),
			func(input *idle.LifecycleInput) {
				input.TransitionID = fence.TransitionID
				input.Succeeded = true
			},
		),
	)
	if commit.Effect != idle.EffectCommitIdleStop || commit.Fence != fence {
		t.Fatalf("persist result = %s/%+v, want commit/%+v", commit.Effect, commit.Fence, fence)
	}

	duplicate := applyLifecycle(
		t,
		commit.State,
		lifecycleInput(
			idle.EventStopIntentPersisted,
			start.Add(2650*time.Millisecond),
			func(input *idle.LifecycleInput) {
				input.TransitionID = fence.TransitionID
				input.Succeeded = true
			},
		),
	)
	if duplicate.Effect != idle.EffectNone {
		t.Fatalf("duplicate persistence effect = %s, want none", duplicate.Effect)
	}

	failed := applyLifecycle(
		t,
		commit.State,
		lifecycleInput(idle.EventStopFinished, start.Add(2700*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = fence.TransitionID
			input.Succeeded = false
			input.Reason = idle.ReasonStopFailed
		}),
	)
	if failed.Effect != idle.EffectReconcileStop {
		t.Fatalf("failed stop effect = %s, want reconcile stop", failed.Effect)
	}

	if failed.State.Lifecycle != idle.LifecycleStopping {
		t.Fatalf("failed stop lifecycle = %s, want stopping", failed.State.Lifecycle)
	}

	reloaded := applyLifecycle(
		t,
		failed.State,
		lifecycleInput(idle.EventTimeoutChanged, start.Add(2800*time.Millisecond), func(input *idle.LifecycleInput) {
			input.Timeout = 30 * time.Second
			input.ConfigRevision = 2
		}),
	)
	if reloaded.State.Lifecycle != idle.LifecycleStopping || reloaded.State.Fence != fence {
		t.Fatal("timeout reload changed a committed stop")
	}
}

func TestLifecycleRejectsMismatchedFence(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 2*time.Second, start)
	prepared := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimerFired, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
			input.TimerEpoch = state.TimerEpoch
		}),
	)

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
	result := applyLifecycle(
		t,
		prepared.State,
		lifecycleInput(idle.EventFencePrepared, start.Add(2500*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = prepared.Prepare.TransitionID
			input.Host = host
			input.Fence = fence
			input.Succeeded = true
		}),
	)

	if result.Effect != idle.EffectAbortIdleStop {
		t.Fatalf("mismatched fence effect = %s, want abort idle stop", result.Effect)
	}

	if result.State.Lifecycle != idle.LifecycleStopping ||
		result.State.Phase != idle.PhaseUnknown ||
		result.State.Reason != idle.ReasonFenceRejected ||
		result.State.Host.Accepting {
		t.Fatalf("mismatched fence state = %s/%s/%s", result.State.Lifecycle, result.State.Phase, result.State.Reason)
	}

	reopenedHost := result.State.Host
	reopenedHost.Accepting = true

	reopened := applyLifecycle(
		t,
		result.State,
		lifecycleInput(idle.EventStopAbortFinished, start.Add(2600*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = prepared.Prepare.TransitionID
			input.Host = reopenedHost
			input.Succeeded = true
		}),
	)
	if reopened.State.Lifecycle != idle.LifecycleRunning || !reopened.State.Host.Accepting {
		t.Fatalf(
			"abort completion state = %s accepting=%t, want running accepting",
			reopened.State.Lifecycle,
			reopened.State.Host.Accepting,
		)
	}
}

func TestLifecyclePersistenceFailureAbortsFence(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state, fence := stoppingLifecycle(t, start)

	result := applyLifecycle(
		t,
		state,
		lifecycleInput(
			idle.EventStopIntentPersisted,
			start.Add(2700*time.Millisecond),
			func(input *idle.LifecycleInput) {
				input.TransitionID = fence.TransitionID
				input.Succeeded = false
			},
		),
	)
	if result.Effect != idle.EffectAbortIdleStop || result.Fence != fence {
		t.Fatalf("persistence failure = %s/%+v, want abort/%+v", result.Effect, result.Fence, fence)
	}

	if result.State.Lifecycle != idle.LifecycleStopping || result.State.Host.Accepting {
		t.Fatalf(
			"persistence failure state = %s accepting=%t, want stopping closed",
			result.State.Lifecycle,
			result.State.Host.Accepting,
		)
	}

	uncertain := applyLifecycle(
		t,
		result.State,
		lifecycleInput(idle.EventStopAbortFinished, start.Add(2800*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = fence.TransitionID
			input.Succeeded = false
		}),
	)
	if uncertain.Effect != idle.EffectReconcileStop ||
		uncertain.State.Lifecycle != idle.LifecycleStopping ||
		uncertain.State.Host.Accepting {
		t.Fatalf(
			"failed abort = %s/%s accepting=%t, want reconcile/stopping/closed",
			uncertain.Effect,
			uncertain.State.Lifecycle,
			uncertain.State.Host.Accepting,
		)
	}

	reopenedHost := uncertain.State.Host
	reopenedHost.Accepting = true

	reopened := applyLifecycle(
		t,
		uncertain.State,
		lifecycleInput(idle.EventStopAbortFinished, start.Add(2900*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = fence.TransitionID
			input.Host = reopenedHost
			input.Succeeded = true
		}),
	)
	if reopened.State.Lifecycle != idle.LifecycleRunning || !reopened.State.Host.Accepting {
		t.Fatalf(
			"successful abort state = %s accepting=%t, want running accepting",
			reopened.State.Lifecycle,
			reopened.State.Host.Accepting,
		)
	}
}

func TestLifecycleConfigChangeAbortsUncommittedStop(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state, fence := stoppingLifecycle(t, start)

	disabled := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimeoutChanged, start.Add(2600*time.Millisecond), func(input *idle.LifecycleInput) {
			input.Timeout = 0
			input.ConfigRevision = 2
		}),
	)
	if disabled.Effect != idle.EffectAbortIdleStop ||
		disabled.Fence != fence ||
		disabled.State.Lifecycle != idle.LifecycleStopping ||
		disabled.State.Reason != idle.ReasonConfigChanged ||
		disabled.State.Host.Accepting {
		t.Fatalf(
			"disabled pending stop = %s/%s/%s accepting=%t, want abort/stopping/config_changed/closed",
			disabled.Effect,
			disabled.State.Lifecycle,
			disabled.State.Reason,
			disabled.State.Host.Accepting,
		)
	}

	stalePersist := applyLifecycle(
		t,
		disabled.State,
		lifecycleInput(
			idle.EventStopIntentPersisted,
			start.Add(2700*time.Millisecond),
			func(input *idle.LifecycleInput) {
				input.TransitionID = fence.TransitionID
				input.Succeeded = true
			},
		),
	)
	if stalePersist.Effect != idle.EffectNone || stalePersist.State != disabled.State {
		t.Fatal("stale persistence callback committed a configuration-invalidated stop")
	}

	reopenedHost := stalePersist.State.Host
	reopenedHost.Accepting = true

	reopened := applyLifecycle(
		t,
		stalePersist.State,
		lifecycleInput(idle.EventStopAbortFinished, start.Add(2800*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = fence.TransitionID
			input.Host = reopenedHost
			input.Succeeded = true
		}),
	)
	if reopened.State.Lifecycle != idle.LifecycleRunning ||
		reopened.State.Phase != idle.PhaseDisabled ||
		reopened.State.Reason != idle.ReasonNone ||
		!reopened.State.Host.Accepting {
		t.Fatalf(
			"reopened disabled state = %s/%s/%s accepting=%t, want running/disabled/none/accepting",
			reopened.State.Lifecycle,
			reopened.State.Phase,
			reopened.State.Reason,
			reopened.State.Host.Accepting,
		)
	}
}

func TestLifecycleIgnoresOutOfOrderFenceResponse(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := quietLifecycle(t, 500*time.Millisecond, start)

	first := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimerFired, start.Add(500*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TimerEpoch = state.TimerEpoch
		}),
	)
	if first.Effect != idle.EffectPrepareIdleStop {
		t.Fatalf("first timer effect = %s, want prepare idle stop", first.Effect)
	}

	host := first.State.Host
	host.Sequence++
	state = applyLifecycle(
		t,
		first.State,
		lifecycleInput(idle.EventHostSnapshot, start.Add(600*time.Millisecond), func(input *idle.LifecycleInput) {
			input.Host = host
		}),
	).State

	second := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimerFired, start.Add(1100*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TimerEpoch = state.TimerEpoch
		}),
	)
	if second.Effect != idle.EffectPrepareIdleStop {
		t.Fatalf("second timer effect = %s, want prepare idle stop", second.Effect)
	}

	firstFence := fenceForPrepare(first.Prepare, start.Add(2*time.Second))
	firstHost := first.State.Host
	firstHost.Accepting = false

	stale := applyLifecycle(
		t,
		second.State,
		lifecycleInput(idle.EventFencePrepared, start.Add(1200*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = first.Prepare.TransitionID
			input.Host = firstHost
			input.Fence = firstFence
			input.Succeeded = true
		}),
	)
	if stale.Effect != idle.EffectAbortIdleStop || stale.Fence != firstFence {
		t.Fatalf("stale fence result = %s/%+v, want abort/%+v", stale.Effect, stale.Fence, firstFence)
	}

	if stale.State != second.State {
		t.Fatal("stale fence response changed the current candidate")
	}

	secondFence := fenceForPrepare(second.Prepare, start.Add(2*time.Second))
	secondHost := second.State.Host
	secondHost.Accepting = false

	current := applyLifecycle(
		t,
		stale.State,
		lifecycleInput(idle.EventFencePrepared, start.Add(1300*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = second.Prepare.TransitionID
			input.Host = secondHost
			input.Fence = secondFence
			input.Succeeded = true
		}),
	)
	if current.Effect != idle.EffectPersistIdleStop || current.State.Fence != secondFence {
		t.Fatalf("current fence result = %s/%+v, want persist/%+v", current.Effect, current.State.Fence, secondFence)
	}
}

func TestLifecycleRejectsStaleRuntimeCallbacks(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	running := quietLifecycle(t, time.Minute, start)

	staleReady := applyLifecycle(
		t,
		running,
		lifecycleInput(idle.EventRuntimeReady, start.Add(time.Second), func(input *idle.LifecycleInput) {
			input.RuntimeEpoch = 2
			input.Host = completeHostSnapshot(2)
		}),
	)
	if staleReady.State != running {
		t.Fatal("runtime-ready callback replaced a running runtime")
	}

	stopping, fence := stoppingLifecycle(t, start)

	staleReady = applyLifecycle(
		t,
		stopping,
		lifecycleInput(idle.EventRuntimeReady, start.Add(2800*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = fence.TransitionID
			input.RuntimeEpoch = 2
			input.Host = completeHostSnapshot(2)
		}),
	)
	if staleReady.State != stopping {
		t.Fatal("runtime-ready callback erased a committed stop")
	}

	off := applyLifecycle(
		t,
		running,
		lifecycleInput(idle.EventRuntimeOff, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
			input.RuntimeEpoch = 1
		}),
	).State

	zeroTransitionReady := applyLifecycle(
		t,
		off,
		lifecycleInput(idle.EventRuntimeReady, start.Add(2500*time.Millisecond), func(input *idle.LifecycleInput) {
			input.RuntimeEpoch = 2
			input.Host = completeHostSnapshot(2)
		}),
	)
	if zeroTransitionReady.State != off {
		t.Fatal("zero-transition readiness revived a host after initial adoption")
	}

	waking := startPersistedWake(t, zeroTransitionReady.State, idle.AttemptResult{
		TransitionID: 1,
		Outcome:      idle.AttemptOutcomeNone,
		Reason:       idle.ReasonNone,
		StartedAt:    start.Add(3 * time.Second),
		FinishedAt:   time.Time{},
	}, start.Add(3*time.Second))

	staleOff := applyLifecycle(
		t,
		waking,
		lifecycleInput(idle.EventRuntimeOff, start.Add(4*time.Second), func(input *idle.LifecycleInput) {
			input.RuntimeEpoch = 1
		}),
	)
	if staleOff.State != waking {
		t.Fatal("old runtime-off callback canceled the current wake")
	}

	ready := applyLifecycle(
		t,
		staleOff.State,
		lifecycleInput(idle.EventWakeFinished, start.Add(5*time.Second), func(input *idle.LifecycleInput) {
			input.Attempt = idle.AttemptResult{
				TransitionID: 1,
				Outcome:      idle.AttemptOutcomeReady,
				Reason:       idle.ReasonNone,
				StartedAt:    start.Add(3 * time.Second),
				FinishedAt:   start.Add(5 * time.Second),
			}
			input.RuntimeEpoch = 2
			input.ConfigRevision = staleOff.State.ConfigRevision
			input.Host = completeHostSnapshot(2)
		}),
	)
	if ready.State.Lifecycle != idle.LifecycleRunning || ready.State.RuntimeEpoch != 2 {
		t.Fatalf("wake completion state = %s/%d, want running/2", ready.State.Lifecycle, ready.State.RuntimeEpoch)
	}
}

func TestLifecyclePersistsWakeBeforeStart(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	state, err := idle.NewLifecycleState(time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	attempt := idle.AttemptResult{
		TransitionID: 1,
		Outcome:      idle.AttemptOutcomeNone,
		Reason:       idle.ReasonNone,
		StartedAt:    start,
		FinishedAt:   time.Time{},
	}

	persist := applyLifecycle(t, state, lifecycleInput(idle.EventWakeStarted, start, func(input *idle.LifecycleInput) {
		input.Attempt = attempt
	}))
	if persist.Effect != idle.EffectPersistWake || persist.State.WakeIntentPersisted {
		t.Fatalf(
			"wake start = %s persisted=%t, want persist effect and pending intent",
			persist.Effect,
			persist.State.WakeIntentPersisted,
		)
	}

	early := applyLifecycle(
		t,
		persist.State,
		lifecycleInput(idle.EventWakeFinished, start.Add(time.Second), func(input *idle.LifecycleInput) {
			input.Attempt = idle.AttemptResult{
				TransitionID: 1,
				Outcome:      idle.AttemptOutcomeReady,
				Reason:       idle.ReasonNone,
				StartedAt:    start,
				FinishedAt:   start.Add(time.Second),
			}
			input.RuntimeEpoch = 1
			input.Host = completeHostSnapshot(1)
		}),
	)
	if early.Effect != idle.EffectNone || early.State != persist.State {
		t.Fatal("wake completed before desired-running intent persisted")
	}

	startWake := applyLifecycle(
		t,
		persist.State,
		lifecycleInput(idle.EventWakeIntentPersisted, start.Add(time.Second), func(input *idle.LifecycleInput) {
			input.TransitionID = 1
			input.Succeeded = true
		}),
	)
	if startWake.Effect != idle.EffectStartWake || !startWake.State.WakeIntentPersisted {
		t.Fatalf(
			"wake persistence = %s persisted=%t, want start effect and persisted intent",
			startWake.Effect,
			startWake.State.WakeIntentPersisted,
		)
	}

	unprovenOff := applyLifecycle(
		t,
		startWake.State,
		lifecycleInput(idle.EventRuntimeOff, start.Add(1500*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = 1
		}),
	)
	if unprovenOff.Effect != idle.EffectNone || unprovenOff.State != startWake.State {
		t.Fatal("runtime-off callback completed a wake before a terminal result")
	}

	duplicate := applyLifecycle(
		t,
		unprovenOff.State,
		lifecycleInput(idle.EventWakeIntentPersisted, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
			input.TransitionID = 1
			input.Succeeded = true
		}),
	)
	if duplicate.Effect != idle.EffectNone {
		t.Fatalf("duplicate wake persistence effect = %s, want none", duplicate.Effect)
	}
}

func TestLifecycleTransitionIDsStayMonotonicAcrossStopAndWake(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	stopping, fence := stoppingLifecycle(t, start)

	committing := applyLifecycle(
		t,
		stopping,
		lifecycleInput(
			idle.EventStopIntentPersisted,
			start.Add(2600*time.Millisecond),
			func(input *idle.LifecycleInput) {
				input.TransitionID = fence.TransitionID
				input.Succeeded = true
			},
		),
	)
	if committing.Effect != idle.EffectCommitIdleStop {
		t.Fatalf("persistence effect = %s, want commit idle stop", committing.Effect)
	}

	off := applyLifecycle(
		t,
		committing.State,
		lifecycleInput(idle.EventStopFinished, start.Add(2700*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = fence.TransitionID
			input.Succeeded = true
		}),
	)
	if off.State.Lifecycle != idle.LifecycleOff {
		t.Fatalf("completed stop lifecycle = %s, want off", off.State.Lifecycle)
	}

	reused := applyLifecycle(
		t,
		off.State,
		lifecycleInput(idle.EventWakeStarted, start.Add(3*time.Second), func(input *idle.LifecycleInput) {
			input.Attempt = idle.AttemptResult{
				TransitionID: fence.TransitionID,
				Outcome:      idle.AttemptOutcomeNone,
				Reason:       idle.ReasonNone,
				StartedAt:    input.At,
				FinishedAt:   time.Time{},
			}
		}),
	)
	if reused.Effect != idle.EffectNone || reused.State != off.State {
		t.Fatal("wake reused an old stop transition ID")
	}

	nextTransition := fence.TransitionID + 1

	next := applyLifecycle(
		t,
		off.State,
		lifecycleInput(idle.EventWakeStarted, start.Add(4*time.Second), func(input *idle.LifecycleInput) {
			input.Attempt = idle.AttemptResult{
				TransitionID: nextTransition,
				Outcome:      idle.AttemptOutcomeNone,
				Reason:       idle.ReasonNone,
				StartedAt:    input.At,
				FinishedAt:   time.Time{},
			}
		}),
	)
	if next.Effect != idle.EffectPersistWake || next.State.TransitionID != nextTransition {
		t.Fatalf("next wake = %s/%d, want persist/%d", next.Effect, next.State.TransitionID, nextTransition)
	}
}

func TestLifecycleWakeReadyRequiresCurrentConfig(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	state, err := idle.NewLifecycleState(time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	state = startPersistedWake(t, state, idle.AttemptResult{
		TransitionID: 1,
		Outcome:      idle.AttemptOutcomeNone,
		Reason:       idle.ReasonNone,
		StartedAt:    start,
		FinishedAt:   time.Time{},
	}, start)
	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimeoutChanged, start.Add(time.Second), func(input *idle.LifecycleInput) {
			input.Timeout = 2 * time.Minute
			input.ConfigRevision = 1
		}),
	).State

	attempt := idle.AttemptResult{
		TransitionID: 1,
		Outcome:      idle.AttemptOutcomeReady,
		Reason:       idle.ReasonNone,
		StartedAt:    start,
		FinishedAt:   start.Add(2 * time.Second),
	}

	stale := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventWakeFinished, attempt.FinishedAt, func(input *idle.LifecycleInput) {
			input.Attempt = attempt
			input.RuntimeEpoch = 1
			input.ConfigRevision = 0
			input.Host = completeHostSnapshot(1)
		}),
	)
	if stale.Effect != idle.EffectReconcileWake ||
		stale.State.Lifecycle != idle.LifecycleWaking ||
		stale.State.Reason != idle.ReasonConfigChanged ||
		stale.State.LastWake.Outcome != idle.AttemptOutcomeNone {
		t.Fatalf(
			"stale config ready = %s/%s/%s, want reconcile/waking/config changed",
			stale.Effect,
			stale.State.Lifecycle,
			stale.State.Reason,
		)
	}

	current := applyLifecycle(
		t,
		stale.State,
		lifecycleInput(idle.EventWakeFinished, start.Add(3*time.Second), func(input *idle.LifecycleInput) {
			attempt.FinishedAt = input.At
			input.Attempt = attempt
			input.RuntimeEpoch = 1
			input.ConfigRevision = 1
			input.Host = completeHostSnapshot(1)
		}),
	)
	if current.State.Lifecycle != idle.LifecycleRunning || current.State.RuntimeEpoch != 1 {
		t.Fatalf("current config ready = %s/%d, want running/1", current.State.Lifecycle, current.State.RuntimeEpoch)
	}
}

func TestLifecycleWakePersistenceFailureRejectsLateReady(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	state, err := idle.NewLifecycleState(time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	pending := applyLifecycle(t, state, lifecycleInput(idle.EventWakeStarted, start, func(input *idle.LifecycleInput) {
		input.Attempt = idle.AttemptResult{
			TransitionID: 1,
			Outcome:      idle.AttemptOutcomeNone,
			Reason:       idle.ReasonNone,
			StartedAt:    start,
			FinishedAt:   time.Time{},
		}
	}))

	failed := applyLifecycle(
		t,
		pending.State,
		lifecycleInput(idle.EventWakeIntentPersisted, start.Add(time.Second), func(input *idle.LifecycleInput) {
			input.TransitionID = 1
			input.Succeeded = false
		}),
	)
	if failed.State.Lifecycle != idle.LifecycleOff ||
		failed.State.LastWake.Outcome != idle.AttemptOutcomeFailed {
		t.Fatalf(
			"persistence failure state = %s/%s, want off/failed",
			failed.State.Lifecycle,
			failed.State.LastWake.Outcome,
		)
	}

	late := applyLifecycle(
		t,
		failed.State,
		lifecycleInput(idle.EventRuntimeReady, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
			input.TransitionID = 1
			input.RuntimeEpoch = 1
			input.Host = completeHostSnapshot(1)
		}),
	)
	if late.State != failed.State {
		t.Fatal("late readiness callback revived a failed wake")
	}
}

func TestLifecycleFailedWakeRequiresReconciliation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		outcome      idle.AttemptOutcome
		reason       idle.Reason
		runtimeEpoch idle.RuntimeEpoch
	}{
		{
			name:         "failed after partial start",
			outcome:      idle.AttemptOutcomeFailed,
			reason:       idle.ReasonWakeFailed,
			runtimeEpoch: 1,
		},
		{
			name:         "timed out with no process",
			outcome:      idle.AttemptOutcomeTimedOut,
			reason:       idle.ReasonWakeTimeout,
			runtimeEpoch: 0,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

			state, err := idle.NewLifecycleState(time.Minute)
			if err != nil {
				t.Fatal(err)
			}

			state = startPersistedWake(t, state, idle.AttemptResult{
				TransitionID: 1,
				Outcome:      idle.AttemptOutcomeNone,
				Reason:       idle.ReasonNone,
				StartedAt:    start,
				FinishedAt:   time.Time{},
			}, start)

			failed := applyLifecycle(
				t,
				state,
				lifecycleInput(idle.EventWakeFinished, start.Add(time.Second), func(input *idle.LifecycleInput) {
					input.Attempt = idle.AttemptResult{
						TransitionID: 1,
						Outcome:      test.outcome,
						Reason:       test.reason,
						StartedAt:    start,
						FinishedAt:   start.Add(time.Second),
					}
				}),
			)
			if failed.Effect != idle.EffectReconcileWake ||
				failed.State.Lifecycle != idle.LifecycleWaking ||
				!failed.State.WakeIntentPersisted {
				t.Fatalf(
					"failed wake = %s/%s persisted=%t, want reconcile/waking/persisted",
					failed.Effect,
					failed.State.Lifecycle,
					failed.State.WakeIntentPersisted,
				)
			}

			lateReady := applyLifecycle(
				t,
				failed.State,
				lifecycleInput(
					idle.EventWakeFinished,
					start.Add(1500*time.Millisecond),
					func(input *idle.LifecycleInput) {
						input.Attempt = idle.AttemptResult{
							TransitionID: 1,
							Outcome:      idle.AttemptOutcomeReady,
							Reason:       idle.ReasonNone,
							StartedAt:    start,
							FinishedAt:   start.Add(1500 * time.Millisecond),
						}
						input.RuntimeEpoch = 1
						input.Host = completeHostSnapshot(1)
					},
				),
			)
			if lateReady.Effect != idle.EffectNone || lateReady.State != failed.State {
				t.Fatal("late ready callback bypassed terminal wake reconciliation")
			}

			stale := applyLifecycle(
				t,
				lateReady.State,
				lifecycleInput(idle.EventRuntimeOff, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
					input.RuntimeEpoch = test.runtimeEpoch
				}),
			)
			if stale.State != failed.State {
				t.Fatal("unscoped runtime-off callback completed wake reconciliation")
			}

			off := applyLifecycle(
				t,
				stale.State,
				lifecycleInput(idle.EventRuntimeOff, start.Add(3*time.Second), func(input *idle.LifecycleInput) {
					input.TransitionID = 1
					input.RuntimeEpoch = test.runtimeEpoch
				}),
			)
			if off.State.Lifecycle != idle.LifecycleOff || off.State.WakeIntentPersisted {
				t.Fatalf(
					"reconciled wake = %s persisted=%t, want off/not persisted",
					off.State.Lifecycle,
					off.State.WakeIntentPersisted,
				)
			}

			if off.State.LastRuntimeEpoch != test.runtimeEpoch {
				t.Fatalf("runtime high-water mark = %d, want %d", off.State.LastRuntimeEpoch, test.runtimeEpoch)
			}

			next := applyLifecycle(
				t,
				off.State,
				lifecycleInput(idle.EventWakeStarted, start.Add(4*time.Second), func(input *idle.LifecycleInput) {
					input.Attempt = idle.AttemptResult{
						TransitionID: 2,
						Outcome:      idle.AttemptOutcomeNone,
						Reason:       idle.ReasonNone,
						StartedAt:    start.Add(4 * time.Second),
						FinishedAt:   time.Time{},
					}
				}),
			)
			if next.Effect != idle.EffectPersistWake {
				t.Fatalf("post-reconciliation wake effect = %s, want persist wake", next.Effect)
			}
		})
	}
}

func TestLifecycleWakeValidatesRuntimeIdentity(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	running := quietLifecycle(t, time.Minute, start)
	off := applyLifecycle(
		t,
		running,
		lifecycleInput(idle.EventRuntimeOff, start.Add(time.Second), func(input *idle.LifecycleInput) {
			input.RuntimeEpoch = 1
		}),
	).State
	waking := startPersistedWake(t, off, idle.AttemptResult{
		TransitionID: 1,
		Outcome:      idle.AttemptOutcomeNone,
		Reason:       idle.ReasonNone,
		StartedAt:    start.Add(2 * time.Second),
		FinishedAt:   time.Time{},
	}, start.Add(2*time.Second))

	missing := applyLifecycle(
		t,
		waking,
		lifecycleInput(idle.EventWakeFinished, start.Add(2500*time.Millisecond), func(input *idle.LifecycleInput) {
			input.Attempt = idle.AttemptResult{
				TransitionID: 1,
				Outcome:      idle.AttemptOutcomeReady,
				Reason:       idle.ReasonNone,
				StartedAt:    start.Add(2 * time.Second),
				FinishedAt:   start.Add(2500 * time.Millisecond),
			}
			input.ConfigRevision = waking.ConfigRevision
		}),
	)
	if missing.Effect != idle.EffectReconcileWake ||
		missing.State.Lifecycle != idle.LifecycleWaking {
		t.Fatalf("missing runtime = %s/%s, want reconcile/waking", missing.Effect, missing.State.Lifecycle)
	}

	regressed := applyLifecycle(
		t,
		missing.State,
		lifecycleInput(idle.EventWakeFinished, start.Add(3*time.Second), func(input *idle.LifecycleInput) {
			input.Attempt = idle.AttemptResult{
				TransitionID: 1,
				Outcome:      idle.AttemptOutcomeReady,
				Reason:       idle.ReasonNone,
				StartedAt:    start.Add(2 * time.Second),
				FinishedAt:   start.Add(3 * time.Second),
			}
			input.RuntimeEpoch = 1
			input.ConfigRevision = missing.State.ConfigRevision
			input.Host = completeHostSnapshot(1)
		}),
	)
	if regressed.Effect != idle.EffectReconcileWake ||
		regressed.State.Lifecycle != idle.LifecycleWaking {
		t.Fatalf("regressed runtime = %s/%s, want reconcile/waking", regressed.Effect, regressed.State.Lifecycle)
	}

	wrongHost := applyLifecycle(
		t,
		regressed.State,
		lifecycleInput(idle.EventWakeFinished, start.Add(4*time.Second), func(input *idle.LifecycleInput) {
			input.Attempt = idle.AttemptResult{
				TransitionID: 1,
				Outcome:      idle.AttemptOutcomeReady,
				Reason:       idle.ReasonNone,
				StartedAt:    start.Add(2 * time.Second),
				FinishedAt:   start.Add(4 * time.Second),
			}
			input.RuntimeEpoch = 2
			input.ConfigRevision = regressed.State.ConfigRevision
			input.Host = completeHostSnapshot(99)
		}),
	)
	if wrongHost.Effect != idle.EffectReconcileWake ||
		wrongHost.State.Lifecycle != idle.LifecycleWaking ||
		wrongHost.State.Reason != idle.ReasonIdentityMismatch ||
		wrongHost.State.LastWake.Outcome != idle.AttemptOutcomeNone {
		t.Fatalf(
			"wrong host = %s/%s/%s, want reconcile/waking/identity mismatch",
			wrongHost.Effect,
			wrongHost.State.Lifecycle,
			wrongHost.State.Reason,
		)
	}

	incompleteHost := completeHostSnapshot(2)
	incompleteHost.Complete = false
	incompleteHost.Reason = idle.ReasonHostIncomplete

	incomplete := applyLifecycle(
		t,
		wrongHost.State,
		lifecycleInput(idle.EventWakeFinished, start.Add(5*time.Second), func(input *idle.LifecycleInput) {
			input.Attempt = idle.AttemptResult{
				TransitionID: 1,
				Outcome:      idle.AttemptOutcomeReady,
				Reason:       idle.ReasonNone,
				StartedAt:    start.Add(2 * time.Second),
				FinishedAt:   start.Add(5 * time.Second),
			}
			input.RuntimeEpoch = 2
			input.ConfigRevision = wrongHost.State.ConfigRevision
			input.Host = incompleteHost
		}),
	)
	if incomplete.Effect != idle.EffectReconcileWake ||
		incomplete.State.Lifecycle != idle.LifecycleWaking ||
		incomplete.State.Reason != idle.ReasonHostIncomplete {
		t.Fatalf(
			"incomplete host = %s/%s/%s, want reconcile/waking/host incomplete",
			incomplete.Effect,
			incomplete.State.Lifecycle,
			incomplete.State.Reason,
		)
	}

	closedHost := completeHostSnapshot(2)
	closedHost.Accepting = false

	closed := applyLifecycle(
		t,
		incomplete.State,
		lifecycleInput(idle.EventWakeFinished, start.Add(6*time.Second), func(input *idle.LifecycleInput) {
			input.Attempt = idle.AttemptResult{
				TransitionID: 1,
				Outcome:      idle.AttemptOutcomeReady,
				Reason:       idle.ReasonNone,
				StartedAt:    start.Add(2 * time.Second),
				FinishedAt:   start.Add(6 * time.Second),
			}
			input.RuntimeEpoch = 2
			input.ConfigRevision = incomplete.State.ConfigRevision
			input.Host = closedHost
		}),
	)
	if closed.Effect != idle.EffectReconcileWake ||
		closed.State.Lifecycle != idle.LifecycleWaking ||
		closed.State.Reason != idle.ReasonNotReady {
		t.Fatalf(
			"closed host = %s/%s/%s, want reconcile/waking/not ready",
			closed.Effect,
			closed.State.Lifecycle,
			closed.State.Reason,
		)
	}

	ready := applyLifecycle(
		t,
		closed.State,
		lifecycleInput(idle.EventWakeFinished, start.Add(7*time.Second), func(input *idle.LifecycleInput) {
			input.Attempt = idle.AttemptResult{
				TransitionID: 1,
				Outcome:      idle.AttemptOutcomeReady,
				Reason:       idle.ReasonNone,
				StartedAt:    start.Add(2 * time.Second),
				FinishedAt:   start.Add(7 * time.Second),
			}
			input.RuntimeEpoch = 2
			input.ConfigRevision = closed.State.ConfigRevision
			input.Host = completeHostSnapshot(2)
		}),
	)
	if ready.State.Lifecycle != idle.LifecycleRunning ||
		ready.State.RuntimeEpoch != 2 ||
		ready.State.Host != completeHostSnapshot(2) {
		t.Fatalf(
			"wake ready state = %s/%d/%+v, want running/2/complete host",
			ready.State.Lifecycle,
			ready.State.RuntimeEpoch,
			ready.State.Host,
		)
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
	state = startPersistedWake(t, state, idle.AttemptResult{
		TransitionID: 1,
		Outcome:      idle.AttemptOutcomeNone,
		Reason:       idle.ReasonNone,
		StartedAt:    start,
		FinishedAt:   time.Time{},
	}, start)
	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventWakeFinished, success.FinishedAt, func(input *idle.LifecycleInput) {
			input.Attempt = success
			input.RuntimeEpoch = 1
			input.Host = completeHostSnapshot(1)
		}),
	).State
	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventRuntimeOff, start.Add(3*time.Second), func(input *idle.LifecycleInput) {
			input.RuntimeEpoch = 1
		}),
	).State

	failure := idle.AttemptResult{
		TransitionID: 2,
		Outcome:      idle.AttemptOutcomeFailed,
		Reason:       idle.ReasonWakeFailed,
		StartedAt:    start.Add(4 * time.Second),
		FinishedAt:   start.Add(5 * time.Second),
	}
	state = startPersistedWake(t, state, idle.AttemptResult{
		TransitionID: 2,
		Outcome:      idle.AttemptOutcomeNone,
		Reason:       idle.ReasonNone,
		StartedAt:    failure.StartedAt,
		FinishedAt:   time.Time{},
	}, failure.StartedAt)
	state = applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventWakeFinished, failure.FinishedAt, func(input *idle.LifecycleInput) {
			input.Attempt = failure
		}),
	).State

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
	if _, err := idle.Transition(
		state,
		lifecycleInput(idle.Event(255), at, nil),
	); !errors.Is(
		err,
		idle.ErrInvalidEvent,
	) {
		t.Fatalf("invalid event error = %v, want invalid event", err)
	}

	if _, err := idle.Transition(
		state,
		lifecycleInput(idle.EventRuntimeOff, time.Time{}, nil),
	); !errors.Is(
		err,
		idle.ErrInvalidTimestamp,
	) {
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
	prepared := applyLifecycle(
		t,
		state,
		lifecycleInput(idle.EventTimerFired, start.Add(2*time.Second), func(input *idle.LifecycleInput) {
			input.TimerEpoch = state.TimerEpoch
		}),
	)

	host := prepared.State.Host
	host.Accepting = false
	fence := idle.Fence{
		Token:         testFenceToken,
		TransitionID:  prepared.Prepare.TransitionID,
		RuntimeEpoch:  prepared.Prepare.RuntimeEpoch,
		BootID:        prepared.Prepare.BootID,
		ObserverEpoch: prepared.Prepare.ObserverEpoch,
		GuestSequence: prepared.Prepare.GuestSequence,
		Deadline:      start.Add(3 * time.Second),
	}
	result := applyLifecycle(
		t,
		prepared.State,
		lifecycleInput(idle.EventFencePrepared, start.Add(2500*time.Millisecond), func(input *idle.LifecycleInput) {
			input.TransitionID = prepared.Prepare.TransitionID
			input.Host = host
			input.Fence = fence
			input.Succeeded = true
		}),
	)

	return result.State, fence
}

func startPersistedWake(
	t *testing.T,
	state idle.LifecycleState,
	attempt idle.AttemptResult,
	at time.Time,
) idle.LifecycleState {
	t.Helper()

	started := applyLifecycle(t, state, lifecycleInput(idle.EventWakeStarted, at, func(input *idle.LifecycleInput) {
		input.Attempt = attempt
	}))
	if started.Effect != idle.EffectPersistWake {
		t.Fatalf("wake start effect = %s, want persist wake", started.Effect)
	}

	persisted := applyLifecycle(
		t,
		started.State,
		lifecycleInput(idle.EventWakeIntentPersisted, at, func(input *idle.LifecycleInput) {
			input.TransitionID = attempt.TransitionID
			input.Succeeded = true
		}),
	)
	if persisted.Effect != idle.EffectStartWake {
		t.Fatalf("wake persistence effect = %s, want start wake", persisted.Effect)
	}

	return persisted.State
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

func fenceForPrepare(prepare idle.PrepareRequest, deadline time.Time) idle.Fence {
	return idle.Fence{
		Token:         testFenceToken,
		TransitionID:  prepare.TransitionID,
		RuntimeEpoch:  prepare.RuntimeEpoch,
		BootID:        prepare.BootID,
		ObserverEpoch: prepare.ObserverEpoch,
		GuestSequence: prepare.GuestSequence,
		Deadline:      deadline,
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
