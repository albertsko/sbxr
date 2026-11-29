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
	Continuous  time.Duration
	Awake       time.Duration
	Uncertainty time.Duration
}

// ReadClocks reads suspend-inclusive and suspend-exclusive monotonic clocks.
func ReadClocks() (ClockSample, error) {
	var awakeBeforeSpec unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &awakeBeforeSpec); err != nil {
		return ClockSample{}, fmt.Errorf("read first CLOCK_MONOTONIC: %w", err)
	}

	var continuousSpec unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &continuousSpec); err != nil {
		return ClockSample{}, fmt.Errorf("read CLOCK_BOOTTIME: %w", err)
	}

	var awakeAfterSpec unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &awakeAfterSpec); err != nil {
		return ClockSample{}, fmt.Errorf("read second CLOCK_MONOTONIC: %w", err)
	}

	awakeBefore, err := timespecDuration(awakeBeforeSpec)
	if err != nil {
		return ClockSample{}, fmt.Errorf("convert first CLOCK_MONOTONIC: %w", err)
	}

	continuous, err := timespecDuration(continuousSpec)
	if err != nil {
		return ClockSample{}, fmt.Errorf("convert CLOCK_BOOTTIME: %w", err)
	}

	awakeAfter, err := timespecDuration(awakeAfterSpec)
	if err != nil {
		return ClockSample{}, fmt.Errorf("convert second CLOCK_MONOTONIC: %w", err)
	}

	if awakeAfter < awakeBefore {
		return ClockSample{}, errors.New("CLOCK_MONOTONIC regressed during sampling")
	}

	awakeSpan := awakeAfter - awakeBefore
	uncertainty := awakeSpan/2 + awakeSpan%2
	awake := awakeBefore + awakeSpan/2

	if continuous < awake && awake-continuous > uncertainty {
		return ClockSample{}, errors.New("CLOCK_BOOTTIME precedes CLOCK_MONOTONIC")
	}

	return ClockSample{
		Continuous:  continuous,
		Awake:       awake,
		Uncertainty: uncertainty,
	}, nil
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
