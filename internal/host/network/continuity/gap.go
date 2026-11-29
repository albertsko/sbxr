package continuity

import (
	"errors"
	"time"
)

// ClockSample is one paired suspend-inclusive and suspend-exclusive reading.
type ClockSample struct {
	Continuous time.Duration
	Awake      time.Duration
}

// SuspendGap describes elapsed physical-host suspend time.
type SuspendGap struct {
	ContinuousElapsed time.Duration
	AwakeElapsed      time.Duration
	Suspended         time.Duration
}

// DetectSuspendGap compares explicit monotonic samples.
func DetectSuspendGap(
	previous ClockSample,
	current ClockSample,
	minimum time.Duration,
) (SuspendGap, bool, error) {
	if minimum <= 0 {
		return SuspendGap{}, false, errors.New("minimum suspend gap must be positive")
	}

	if previous.Continuous < 0 ||
		previous.Awake < 0 ||
		current.Continuous < 0 ||
		current.Awake < 0 {
		return SuspendGap{}, false, errors.New("monotonic clock sample is negative")
	}

	if current.Continuous < previous.Continuous || current.Awake < previous.Awake {
		return SuspendGap{}, false, errors.New("monotonic clock sample regressed")
	}

	continuousElapsed := current.Continuous - previous.Continuous
	awakeElapsed := current.Awake - previous.Awake
	gap := SuspendGap{
		ContinuousElapsed: continuousElapsed,
		AwakeElapsed:      awakeElapsed,
		Suspended:         0,
	}

	if awakeElapsed > continuousElapsed {
		if awakeElapsed-continuousElapsed >= minimum {
			return SuspendGap{}, false, errors.New("suspend-exclusive clock advanced too far")
		}

		return gap, false, nil
	}

	gap.Suspended = continuousElapsed - awakeElapsed

	return gap, gap.Suspended >= minimum, nil
}
