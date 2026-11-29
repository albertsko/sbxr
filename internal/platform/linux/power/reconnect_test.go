package power

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestWatchWithReconnectReportsCoverageAndRefresh(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	attempts := 0
	events := make([]Event, 0, 3)

	err := watchWithReconnect(
		ctx,
		func(event Event) {
			events = append(events, event)
		},
		func(ctx context.Context, onEvent func(Event)) error {
			attempts++

			if attempts == 1 {
				onEvent(EventRefresh)
				onEvent(EventCoverageLost)

				return errors.New("injected bus replacement")
			}

			if attempts == 2 {
				return errors.New("injected reconnect failure")
			}

			onEvent(EventRefresh)
			cancel()

			return ctx.Err()
		},
		time.Nanosecond,
	)
	if err != nil {
		t.Fatal(err)
	}

	want := []Event{EventRefresh, EventCoverageLost, EventRefresh}
	if !slices.Equal(events, want) {
		t.Errorf("events = %v, want %v", events, want)
	}

	if attempts != 3 {
		t.Errorf("connection attempts = %d, want 3", attempts)
	}
}
