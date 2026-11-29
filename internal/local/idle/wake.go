package idle

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// WakeFailureCooldown prevents queued followers from creating a retry storm.
	WakeFailureCooldown = time.Second
)

var (
	// ErrQueueFull means the per-host wake wait set reached its fixed bound.
	ErrQueueFull = errors.New("idle wake queue is full")
	// ErrWakeCooldown means a failed wake is still in its retry cooldown.
	ErrWakeCooldown = errors.New("idle wake is cooling down")
)

// WakeGroup owns at most one daemon-lifetime wake attempt.
//
// WakeGroup starts no goroutines. The caller that receives leader=true owns
// execution of the attempt and must call Complete regardless of client
// cancellation.
type WakeGroup struct {
	mu sync.Mutex

	current       *wakeAttempt
	next          TransitionID
	cooldownUntil time.Time
}

// WakeWaiter waits for the shared immutable result of one wake attempt.
//
// A WakeWaiter must not be copied after first use.
type WakeWaiter struct {
	group    *WakeGroup
	attempt  *wakeAttempt
	detached atomic.Bool
}

type wakeAttempt struct {
	id        TransitionID
	startedAt time.Time
	done      chan struct{}
	result    AttemptResult
	waiters   int
}

// NewWakeGroup returns an idle wake-attempt group.
func NewWakeGroup() *WakeGroup {
	return &WakeGroup{
		mu:            sync.Mutex{},
		current:       nil,
		next:          0,
		cooldownUntil: time.Time{},
	}
}

// Join joins the current attempt or creates one daemon-owned attempt after the
// lifecycle transition high-water mark.
//
// The boolean result reports whether the caller must execute the new attempt.
func (group *WakeGroup) Join(
	at time.Time,
	after TransitionID,
) (*WakeWaiter, bool, error) {
	if at.IsZero() {
		return nil, false, ErrInvalidTimestamp
	}

	group.mu.Lock()
	defer group.mu.Unlock()

	if group.current != nil {
		if after > group.current.id {
			return nil, false, ErrInvalidState
		}

		if group.current.waiters >= MaxPendingWakeClients {
			return nil, false, ErrQueueFull
		}

		group.current.waiters++

		return newWakeWaiter(group, group.current), false, nil
	}

	if at.Before(group.cooldownUntil) {
		return nil, false, ErrWakeCooldown
	}

	if after > group.next {
		group.next = after
	}

	if group.next == TransitionID(math.MaxUint64) {
		return nil, false, ErrCounterOverflow
	}

	group.next++
	group.current = &wakeAttempt{
		id:        group.next,
		startedAt: at,
		done:      make(chan struct{}),
		result:    AttemptResult{},
		waiters:   1,
	}

	return newWakeWaiter(group, group.current), true, nil
}

// Complete publishes one terminal result to every follower.
//
// Complete reports false for stale, duplicate, malformed, or time-regressing
// completion. A failed or timed-out result starts the fixed cooldown.
func (group *WakeGroup) Complete(id TransitionID, outcome AttemptOutcome, reason Reason, at time.Time) bool {
	if id == 0 ||
		(outcome != AttemptOutcomeReady &&
			outcome != AttemptOutcomeFailed &&
			outcome != AttemptOutcomeTimedOut) ||
		!reason.IsAReason() ||
		at.IsZero() {
		return false
	}

	group.mu.Lock()
	defer group.mu.Unlock()

	attempt := group.current
	if attempt == nil || attempt.id != id || at.Before(attempt.startedAt) {
		return false
	}

	reason = normalizeWakeReason(outcome, reason)
	attempt.result = AttemptResult{
		TransitionID: attempt.id,
		Outcome:      outcome,
		Reason:       reason,
		StartedAt:    attempt.startedAt,
		FinishedAt:   at,
	}

	group.current = nil
	if outcome == AttemptOutcomeReady {
		group.cooldownUntil = time.Time{}
	} else {
		group.cooldownUntil = at.Add(WakeFailureCooldown)
	}

	close(attempt.done)

	return true
}

// TransitionID returns the shared attempt identifier.
func (waiter *WakeWaiter) TransitionID() TransitionID {
	if waiter == nil || waiter.attempt == nil {
		return 0
	}

	return waiter.attempt.id
}

// StartedAt returns the shared attempt start time.
func (waiter *WakeWaiter) StartedAt() time.Time {
	if waiter == nil || waiter.attempt == nil {
		return time.Time{}
	}

	return waiter.attempt.startedAt
}

// Wait blocks until the shared attempt completes or ctx is canceled.
func (waiter *WakeWaiter) Wait(ctx context.Context) (AttemptResult, error) {
	if waiter == nil || waiter.attempt == nil {
		return AttemptResult{}, ErrInvalidState
	}

	select {
	case <-waiter.attempt.done:
		waiter.detach()

		return waiter.attempt.result, nil
	default:
	}

	select {
	case <-waiter.attempt.done:
		waiter.detach()

		return waiter.attempt.result, nil
	case <-ctx.Done():
		select {
		case <-waiter.attempt.done:
			waiter.detach()

			return waiter.attempt.result, nil
		default:
			waiter.detach()

			return AttemptResult{}, fmt.Errorf("wait for idle wake: %w", ctx.Err())
		}
	}
}

// Cancel removes one follower without canceling the daemon-owned attempt.
func (waiter *WakeWaiter) Cancel() bool {
	if waiter == nil || waiter.attempt == nil {
		return false
	}

	return waiter.detach()
}

func (waiter *WakeWaiter) detach() bool {
	if !waiter.detached.CompareAndSwap(false, true) {
		return false
	}

	waiter.group.mu.Lock()
	defer waiter.group.mu.Unlock()

	if waiter.attempt.waiters > 0 {
		waiter.attempt.waiters--
	}

	return true
}

func newWakeWaiter(group *WakeGroup, attempt *wakeAttempt) *WakeWaiter {
	return &WakeWaiter{
		group:    group,
		attempt:  attempt,
		detached: atomic.Bool{},
	}
}

func normalizeWakeReason(outcome AttemptOutcome, reason Reason) Reason {
	if outcome == AttemptOutcomeReady {
		return ReasonNone
	}

	if reason != ReasonNone {
		return reason
	}

	if outcome == AttemptOutcomeTimedOut {
		return ReasonWakeTimeout
	}

	return ReasonWakeFailed
}
