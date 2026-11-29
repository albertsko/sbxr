package idle_test

import (
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/idle"
)

func FuzzActivityCounts(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	f.Add([]byte{255, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		counts := activityCountsFromBytes(data)

		kind := idle.Kind(0)
		if len(data) > 0 {
			kind = idle.Kind(data[0])
		}

		_, ok := counts.Count(kind)
		if ok != kind.IsAKind() {
			t.Fatalf("Count(%d) validity = %t, enum validity = %t", kind, ok, kind.IsAKind())
		}

		if counts.Empty() != (counts.Total() == 0) {
			t.Fatalf("Empty() = %t with total %d", counts.Empty(), counts.Total())
		}
	})
}

func FuzzLifecycleTransitions(f *testing.F) {
	f.Add([]byte{0, 3, 4, 5, 6, 7, 8, 9, 10, 11})
	f.Add([]byte{3, 3, 3, 5, 5, 5})
	f.Add([]byte{255, 254, 253})
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		const step = 100 * time.Millisecond

		start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

		state, err := idle.NewLifecycleState(5 * time.Second)
		if err != nil {
			t.Fatal(err)
		}

		for index, value := range data {
			at := start.Add(time.Duration(index+1) * step)
			event := idle.Event(value % 16)
			input := fuzzLifecycleInput(state, event, at, value)

			result, err := idle.Transition(state, input)
			if err != nil {
				continue
			}

			state = result.State
			assertLifecycleInvariants(t, state)
			_ = state.Status()
		}
	})
}

func activityCountsFromBytes(data []byte) idle.ActivityCounts {
	byteAt := func(index int) uint32 {
		if index >= len(data) {
			return 0
		}

		return uint32(data[index])
	}

	return idle.ActivityCounts{
		DockerConnections:      byteAt(1),
		GuestDockerConnections: byteAt(2),
		Containers:             byteAt(3),
		Builds:                 byteAt(4),
		BuildKitSessions:       byteAt(5),
		Exec:                   byteAt(6),
		Attach:                 byteAt(7),
		PublishedTCP:           byteAt(8),
		PublishedUDP:           byteAt(9),
		EgressTCP:              byteAt(10),
		EgressUDP:              byteAt(11),
		DNSQueries:             byteAt(12),
		HostShell:              byteAt(13),
		HostRPC:                byteAt(14),
	}
}

func fuzzLifecycleInput(
	state idle.LifecycleState,
	event idle.Event,
	at time.Time,
	value byte,
) idle.LifecycleInput {
	input := lifecycleInput(event, at, nil)

	switch event {
	case idle.EventRuntimeReady:
		input.RuntimeEpoch = idle.RuntimeEpoch(value%4 + 1)
		input.ConfigRevision = idle.ConfigRevision(value)
		input.Host = completeHostSnapshot(input.RuntimeEpoch)
	case idle.EventRuntimeOff:
		input.RuntimeEpoch = state.RuntimeEpoch
		if state.Lifecycle == idle.LifecycleWaking && value&1 == 0 {
			input.TransitionID = state.TransitionID
		}
	case idle.EventHostSnapshot:
		input.Host = state.Host
		input.Host.Sequence += idle.MutationSequence(value % 3)
		input.Host.Counts = activityCountsFromBytes([]byte{value, value % 2})

		input.Host.Complete = value&4 == 0
		if input.Host.Complete {
			input.Host.Reason = idle.ReasonNone
		} else {
			input.Host.Reason = idle.ReasonHostIncomplete
		}
	case idle.EventGuestSnapshot:
		input.Guest = state.Guest
		if input.Guest.RuntimeEpoch == 0 {
			input.Guest = completeGuestSnapshot(state.RuntimeEpoch)
		}

		input.Guest.Sequence += idle.MutationSequence(value % 3)
		input.Guest.Counts = activityCountsFromBytes([]byte{value, value % 2})

		input.Guest.Complete = value&4 == 0
		if input.Guest.Complete {
			input.Guest.Reason = idle.ReasonNone
		} else {
			input.Guest.Reason = idle.ReasonGuestIncomplete
		}
	case idle.EventTimeoutChanged:
		input.Timeout = time.Duration(int8(value)) * time.Second
		input.ConfigRevision = idle.ConfigRevision(value)
	case idle.EventTimerFired:
		input.TimerEpoch = state.TimerEpoch - idle.TimerEpoch(value%2)
	case idle.EventContinuity:
		input.Continuity = idle.ContinuityEvent{
			Kind:               idle.ContinuityKind(value % 7),
			At:                 at,
			ResolverGeneration: idle.ResolverGeneration(value),
		}
	case idle.EventFencePrepared:
		input.TransitionID = state.Candidate.TransitionID
		input.Host = state.Host
		input.Host.Accepting = false
		input.Fence = idle.Fence{
			Token:         "fuzz-fence",
			TransitionID:  state.Candidate.TransitionID,
			RuntimeEpoch:  state.Candidate.RuntimeEpoch,
			BootID:        state.Candidate.BootID,
			ObserverEpoch: state.Candidate.ObserverEpoch,
			GuestSequence: state.Candidate.GuestSequence,
			Deadline:      at.Add(time.Second),
		}
		input.Succeeded = value&1 == 0
	case idle.EventStopIntentPersisted, idle.EventStopFinished:
		input.TransitionID = state.Fence.TransitionID
		input.Succeeded = value&1 == 0
		input.Reason = idle.ReasonStopFailed
	case idle.EventWakeStarted:
		input.Attempt = idle.AttemptResult{
			TransitionID: state.TransitionID + 1,
			Outcome:      idle.AttemptOutcomeNone,
			Reason:       idle.ReasonNone,
			StartedAt:    at,
			FinishedAt:   time.Time{},
		}
	case idle.EventWakeFinished:
		input.Attempt = idle.AttemptResult{
			TransitionID: state.TransitionID,
			Outcome:      idle.AttemptOutcome(value%3 + 1),
			Reason:       idle.ReasonNone,
			StartedAt:    state.LastWake.StartedAt,
			FinishedAt:   at.Add(stepForFuzz(value)),
		}
		input.RuntimeEpoch = idle.RuntimeEpoch(value%4 + 1)
		input.ConfigRevision = state.ConfigRevision
		input.Host = completeHostSnapshot(input.RuntimeEpoch)
	case idle.EventWakeIntentPersisted:
		input.TransitionID = state.TransitionID
		input.Succeeded = value&1 == 0
	case idle.EventStopAbortFinished:
		input.TransitionID = state.Candidate.TransitionID
		input.Host = state.Host
		input.Host.Accepting = true
		input.Succeeded = value&1 == 0
	}

	return input
}

func stepForFuzz(value byte) time.Duration {
	return time.Duration(value%4) * time.Millisecond
}

func assertLifecycleInvariants(t *testing.T, state idle.LifecycleState) {
	t.Helper()

	if !state.Lifecycle.IsALifecycle() {
		t.Fatalf("invalid lifecycle %d", state.Lifecycle)
	}

	if !state.Phase.IsAPhase() {
		t.Fatalf("invalid phase %d", state.Phase)
	}

	if !state.Reason.IsAReason() {
		t.Fatalf("invalid reason %d", state.Reason)
	}

	if state.Timeout < 0 {
		t.Fatalf("negative timeout %s", state.Timeout)
	}

	if state.RuntimeEpoch > state.LastRuntimeEpoch {
		t.Fatalf("runtime epoch %d exceeds high-water mark %d", state.RuntimeEpoch, state.LastRuntimeEpoch)
	}

	if state.WakeIntentPersisted && state.Lifecycle != idle.LifecycleWaking {
		t.Fatalf("persisted wake intent in lifecycle %s", state.Lifecycle)
	}

	if (state.Lifecycle == idle.LifecycleRunning || state.Lifecycle == idle.LifecycleStopping) &&
		state.RuntimeEpoch == 0 {
		t.Fatalf("lifecycle %s has zero runtime epoch", state.Lifecycle)
	}

	if state.Lifecycle == idle.LifecycleOff && state.Phase != idle.PhaseOff {
		t.Fatalf("off lifecycle has phase %s", state.Phase)
	}

	if state.Lifecycle == idle.LifecycleWaking && state.RuntimeEpoch != 0 {
		t.Fatalf("waking lifecycle has runtime epoch %d", state.RuntimeEpoch)
	}

	if state.Candidate.TransitionID != 0 &&
		state.Lifecycle != idle.LifecycleRunning &&
		state.Lifecycle != idle.LifecycleStopping {
		t.Fatalf("lifecycle %s retains stop candidate %d", state.Lifecycle, state.Candidate.TransitionID)
	}

	if state.Fence.Token != "" && state.Lifecycle != idle.LifecycleStopping {
		t.Fatalf("lifecycle %s retains stop fence", state.Lifecycle)
	}

	if state.Phase != idle.PhaseCountdown {
		return
	}

	if state.QuietSince.IsZero() || state.Deadline.Before(state.QuietSince) {
		t.Fatalf("invalid countdown %s to %s", state.QuietSince, state.Deadline)
	}
}
