package power

import (
	"context"
	"errors"
	"time"
)

func watchWithReconnect(
	ctx context.Context,
	onEvent func(Event),
	watch func(context.Context, func(Event)) error,
	delay time.Duration,
) error {
	coverageLost := false
	emit := func(event Event) {
		switch event {
		case EventRefresh:
			coverageLost = false
		case EventCoverageLost:
			coverageLost = true
		case EventSuspend, EventResume:
		}

		onEvent(event)
	}

	for {
		err := watch(ctx, emit)
		if ctx.Err() != nil {
			return nil //nolint:nilerr // Context cancellation is normal observer shutdown.
		}

		if err == nil {
			return errors.New("logind power observer stopped without an error")
		}

		if !coverageLost {
			coverageLost = true

			onEvent(EventCoverageLost)
		}

		timer := time.NewTimer(delay)

		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}

			return nil
		case <-timer.C:
		}
	}
}
