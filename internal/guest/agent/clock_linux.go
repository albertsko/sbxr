package agent

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

func clockBootTime() (time.Duration, error) {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts); err != nil {
		return 0, fmt.Errorf("clock_gettime(CLOCK_BOOTTIME): %w", err)
	}

	return time.Duration(ts.Nano()), nil
}

func setClockRealtime(target int64) error {
	ts := unix.NsecToTimespec(target)
	if err := unix.ClockSettime(unix.CLOCK_REALTIME, &ts); err != nil {
		return fmt.Errorf("clock_settime(CLOCK_REALTIME): %w", err)
	}

	return nil
}
