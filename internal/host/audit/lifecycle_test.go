package audit

import (
	"errors"
	"testing"
	"time"
)

func TestLifecycleAudit(t *testing.T) {
	t.Parallel()

	log := openTestLog(t, t.TempDir(), Options{})

	transitions := []struct {
		kind    LifecycleKind
		outcome LifecycleOutcome
	}{
		{IdleStopStarted, Started},
		{IdleStopCompleted, Completed},
		{IdleStopFailed, Failed},
		{WakeStarted, Started},
		{WakeReady, Ready},
		{WakeFailed, TimedOut},
	}
	for _, transition := range transitions {
		if err := log.AppendLifecycle(Lifecycle{
			Host: testHost + "\n", Kind: transition.kind, Reason: Recovery,
			Outcome: transition.outcome, Attempt: 7, RuntimeEpoch: 42, Duration: 48 * time.Hour,
		}); err != nil {
			t.Fatal(err)
		}
	}

	events, _, err := log.Query(t.Context(), Filter{}, 0, 10)
	if err != nil || len(events) != len(transitions) {
		t.Fatalf("query returned %d events, error %v", len(events), err)
	}

	for i, event := range events {
		if event.Host != testHost || event.Attempt != 7 || event.RuntimeEpoch != 42 ||
			event.DurationMS != uint64(maxLifecycleDuration.Milliseconds()) || event.Reason != string(Recovery) ||
			event.Kind != string(transitions[i].kind) || event.Outcome != transitions[i].outcome {
			t.Fatalf("unexpected lifecycle record %+v", event)
		}
	}

	denied, _, err := log.Query(t.Context(), Filter{Verdict: verdictDeny}, 0, 10)
	if err != nil || len(denied) != 0 {
		t.Fatalf("denied query returned %d events, error %v", len(denied), err)
	}

	if _, ok := log.LastDenied(testHost); ok {
		t.Fatal("lifecycle record became last denial")
	}
}

func TestInvalidLifecycleDoesNotAppend(t *testing.T) {
	t.Parallel()

	log := openTestLog(t, t.TempDir(), Options{})

	value := Lifecycle{
		Host:         testHost,
		Kind:         WakeFailed,
		Attempt:      1,
		RuntimeEpoch: 2,
		Outcome:      Failed,
		Reason:       "raw backend error",
	}
	if err := log.AppendLifecycle(value); !errors.Is(err, errInvalidEvent) {
		t.Fatalf("free-form reason: %v", err)
	}

	event := deniedEvent("example.com")

	event.Kind = string(WakeFailed)
	if err := log.Append(event); !errors.Is(err, errInvalidEvent) {
		t.Fatalf("lifecycle carrying egress fields: %v", err)
	}

	events, _, err := log.Query(t.Context(), Filter{}, 0, 10)
	if err != nil || len(events) != 0 {
		t.Fatalf("unexpected records: %+v, %v", events, err)
	}
}
