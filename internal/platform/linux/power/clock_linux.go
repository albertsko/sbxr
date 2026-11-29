package power

import (
	"errors"
	"fmt"
	"math"
	"time"

	"golang.org/x/sys/unix"
)

// ClockSample is one paired physical-host monotonic clock reading.
type ClockSample struct {
	Continuous time.Duration
	Awake      time.Duration
}

// ReadClocks reads suspend-inclusive and suspend-exclusive monotonic clocks.
func ReadClocks() (ClockSample, error) {
	var awakeSpec unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &awakeSpec); err != nil {
		return ClockSample{}, fmt.Errorf("read CLOCK_MONOTONIC: %w", err)
	}

	var continuousSpec unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &continuousSpec); err != nil {
		return ClockSample{}, fmt.Errorf("read CLOCK_BOOTTIME: %w", err)
	}

	awake, err := timespecDuration(awakeSpec)
	if err != nil {
		return ClockSample{}, fmt.Errorf("convert CLOCK_MONOTONIC: %w", err)
	}

	continuous, err := timespecDuration(continuousSpec)
	if err != nil {
		return ClockSample{}, fmt.Errorf("convert CLOCK_BOOTTIME: %w", err)
	}

	if continuous < awake {
		return ClockSample{}, errors.New("CLOCK_BOOTTIME precedes CLOCK_MONOTONIC")
	}

	return ClockSample{Continuous: continuous, Awake: awake}, nil
}

func timespecDuration(value unix.Timespec) (time.Duration, error) {
	if value.Sec < 0 || value.Nsec < 0 || value.Nsec >= int64(time.Second) {
		return 0, errors.New("clock returned an invalid timespec")
	}

	if value.Sec > math.MaxInt64/int64(time.Second) {
		return 0, errors.New("clock duration overflows")
	}

	seconds := time.Duration(value.Sec) * time.Second
	nanoseconds := time.Duration(value.Nsec)

	if seconds > time.Duration(math.MaxInt64)-nanoseconds {
		return 0, errors.New("clock duration overflows")
	}

	return seconds + nanoseconds, nil
}
