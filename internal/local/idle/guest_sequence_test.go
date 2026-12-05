package idle_test

import (
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/idle"
)

func TestInventoryOnlyReleaseStartsFullIdleInterval(t *testing.T) {
	t.Parallel()

	const timeout = 10 * time.Second

	start := time.Unix(100, 0)
	state := quietLifecycle(t, timeout, start)
	guest := state.Guest
	observe := func(at time.Time) {
		state = applyLifecycle(t, state, lifecycleInput(idle.EventGuestSnapshot, at, func(input *idle.LifecycleInput) {
			input.Guest = guest
		})).State
	}

	guest.Sequence++
	guest.Counts.GuestDockerConnections = 1

	observe(start)

	busy := state.Guest

	released := start.Add(6 * time.Second)
	guest.Counts.GuestDockerConnections = 0

	observe(released)

	if state.Phase != idle.PhaseUnknown || state.Reason != idle.ReasonSequenceRegression || state.Guest != busy {
		t.Fatalf("contradictory inventory refreshed or replaced the accepted sample: %+v", state)
	}

	guest.Sequence++

	observe(released)

	if state.Phase != idle.PhaseCountdown || !state.QuietSince.Equal(released) ||
		!state.Deadline.Equal(released.Add(timeout)) {
		t.Fatalf("fresh release did not start a full quiet interval: %+v", state)
	}
}
