package daemon

import (
	"context"
	"fmt"

	"github.com/albertsko/sbxr/internal/host/network/continuity"
	"github.com/albertsko/sbxr/internal/platform/linux/power"
)

type nativePowerEvent = power.Event

const (
	nativeSuspend      = power.EventSuspend
	nativeResume       = power.EventResume
	nativeRefresh      = power.EventRefresh
	nativeCoverageLost = power.EventCoverageLost
)

func watchNativePower(ctx context.Context, report func(nativePowerEvent)) error {
	if err := power.Watch(ctx, report); err != nil {
		return fmt.Errorf("watch logind power events: %w", err)
	}

	return nil
}

func readContinuityClocks() (continuity.ClockSample, error) {
	sample, err := power.ReadClocks()

	return continuity.ClockSample(sample), err
}
