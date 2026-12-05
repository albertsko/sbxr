package idle_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/idle"
)

func TestWakeGroupSharesOneResult(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	group := idle.NewWakeGroup()

	leader, starts, err := group.Join(start, 0)
	if err != nil {
		t.Fatal(err)
	}

	if !starts {
		t.Fatal("first waiter is not the leader")
	}

	follower, starts, err := group.Join(start.Add(time.Millisecond), 0)
	if err != nil {
		t.Fatal(err)
	}

	if starts {
		t.Fatal("follower started a second attempt")
	}

	if follower.TransitionID() != leader.TransitionID() {
		t.Fatalf("follower attempt = %d, want %d", follower.TransitionID(), leader.TransitionID())
	}

	finishedAt := start.Add(2 * time.Second)
	if !group.Complete(leader.TransitionID(), idle.AttemptOutcomeReady, idle.ReasonNone, finishedAt) {
		t.Fatal("complete shared attempt")
	}

	leaderResult, err := leader.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	followerResult, err := follower.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if leaderResult != followerResult {
		t.Fatalf("leader result = %+v, follower result = %+v", leaderResult, followerResult)
	}

	if leaderResult.Outcome != idle.AttemptOutcomeReady {
		t.Fatalf("outcome = %s, want ready", leaderResult.Outcome)
	}
}

func TestWakeGroupStartsAfterLifecycleTransition(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	group := idle.NewWakeGroup()

	leader, starts, err := group.Join(start, 41)
	if err != nil {
		t.Fatal(err)
	}

	if !starts || leader.TransitionID() != 42 {
		t.Fatalf("leader = starts:%t transition:%d, want true/42", starts, leader.TransitionID())
	}

	follower, starts, err := group.Join(start, 42)
	if err != nil {
		t.Fatal(err)
	}

	if starts || follower.TransitionID() != 42 {
		t.Fatalf("follower = starts:%t transition:%d, want false/42", starts, follower.TransitionID())
	}

	if _, _, err := group.Join(start, 43); !errors.Is(err, idle.ErrInvalidState) {
		t.Fatalf("Join(newer transition) error = %v, want invalid state", err)
	}

	if !group.Complete(42, idle.AttemptOutcomeReady, idle.ReasonNone, start.Add(time.Second)) {
		t.Fatal("complete transition 42")
	}
}

func TestWakeGroupCancellationDoesNotCancelAttempt(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	group := idle.NewWakeGroup()

	leader, _, err := group.Join(start, 0)
	if err != nil {
		t.Fatal(err)
	}

	follower, _, err := group.Join(start, 0)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := leader.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("leader Wait() error = %v, want canceled", err)
	}

	if !group.Complete(leader.TransitionID(), idle.AttemptOutcomeReady, idle.ReasonNone, start.Add(time.Second)) {
		t.Fatal("canceled leader stopped shared completion")
	}

	result, err := follower.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if result.Outcome != idle.AttemptOutcomeReady {
		t.Fatalf("follower outcome = %s, want ready", result.Outcome)
	}
}

func TestWakeGroupBoundsQueue(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	group := idle.NewWakeGroup()
	waiters := make([]*idle.WakeWaiter, 0, idle.MaxPendingWakeClients)

	for range idle.MaxPendingWakeClients {
		waiter, _, err := group.Join(start, 0)
		if err != nil {
			t.Fatal(err)
		}

		waiters = append(waiters, waiter)
	}

	if _, _, err := group.Join(start, 0); !errors.Is(err, idle.ErrQueueFull) {
		t.Fatalf("full queue error = %v, want queue full", err)
	}

	for _, waiter := range waiters {
		waiter.Cancel()
	}

	if !group.Complete(
		waiters[0].TransitionID(),
		idle.AttemptOutcomeFailed,
		idle.ReasonWakeFailed,
		start.Add(time.Second),
	) {
		t.Fatal("complete attempt after every waiter canceled")
	}
}

func TestWakeGroupFailureCooldown(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	group := idle.NewWakeGroup()

	first, starts, err := group.Join(start, 0)
	if err != nil {
		t.Fatal(err)
	}

	if !starts {
		t.Fatal("first attempt has no leader")
	}

	if !group.Complete(first.TransitionID(), idle.AttemptOutcomeFailed, idle.ReasonNone, start.Add(time.Second)) {
		t.Fatal("complete failed attempt")
	}

	if _, _, err := group.Join(start.Add(1500*time.Millisecond), 0); !errors.Is(err, idle.ErrWakeCooldown) {
		t.Fatalf("cooldown join error = %v, want wake cooldown", err)
	}

	next, starts, err := group.Join(start.Add(2*time.Second), 0)
	if err != nil {
		t.Fatal(err)
	}

	if !starts {
		t.Fatal("post-cooldown attempt has no leader")
	}

	if next.TransitionID() == first.TransitionID() {
		t.Fatal("post-cooldown attempt reused transition ID")
	}
}

func TestWakeGroupIgnoresStaleCompletion(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	group := idle.NewWakeGroup()

	waiter, _, err := group.Join(start, 0)
	if err != nil {
		t.Fatal(err)
	}

	if group.Complete(waiter.TransitionID()+1, idle.AttemptOutcomeReady, idle.ReasonNone, start.Add(time.Second)) {
		t.Fatal("stale completion succeeded")
	}

	if !group.Complete(waiter.TransitionID(), idle.AttemptOutcomeTimedOut, idle.ReasonNone, start.Add(time.Second)) {
		t.Fatal("current completion failed")
	}

	result, err := waiter.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if result.Outcome != idle.AttemptOutcomeTimedOut || result.Reason != idle.ReasonWakeTimeout {
		t.Fatalf("result = %s/%s, want timed_out/wake_timeout", result.Outcome, result.Reason)
	}
}

func TestWakeGroupConcurrentFollowers(t *testing.T) {
	t.Parallel()

	const followerCount = 100

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	group := idle.NewWakeGroup()
	waiters := make([]*idle.WakeWaiter, 0, followerCount)

	for range followerCount {
		waiter, _, err := group.Join(start, 0)
		if err != nil {
			t.Fatal(err)
		}

		waiters = append(waiters, waiter)
	}

	results := make([]idle.AttemptResult, followerCount)

	var wg sync.WaitGroup
	for index, waiter := range waiters {
		wg.Go(func() {
			result, err := waiter.Wait(t.Context())
			if err != nil {
				t.Error(err)

				return
			}

			results[index] = result
		})
	}

	if !group.Complete(waiters[0].TransitionID(), idle.AttemptOutcomeReady, idle.ReasonNone, start.Add(time.Second)) {
		t.Fatal("complete attempt")
	}

	wg.Wait()

	for index, result := range results {
		if result != results[0] {
			t.Fatalf("result %d = %+v, want %+v", index, result, results[0])
		}
	}
}

func TestWakeGroupRejectsInvalidCompletion(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	group := idle.NewWakeGroup()

	waiter, _, err := group.Join(start, 0)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		id      idle.TransitionID
		outcome idle.AttemptOutcome
		reason  idle.Reason
		at      time.Time
	}{
		{
			name:    "zero ID",
			id:      0,
			outcome: idle.AttemptOutcomeReady,
			reason:  idle.ReasonNone,
			at:      start.Add(time.Second),
		},
		{
			name:    "nonterminal outcome",
			id:      waiter.TransitionID(),
			outcome: idle.AttemptOutcomeNone,
			reason:  idle.ReasonNone,
			at:      start.Add(time.Second),
		},
		{
			name:    "time regression",
			id:      waiter.TransitionID(),
			outcome: idle.AttemptOutcomeReady,
			reason:  idle.ReasonNone,
			at:      start.Add(-time.Second),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if group.Complete(test.id, test.outcome, test.reason, test.at) {
				t.Fatal("invalid completion succeeded")
			}
		})
	}
}
