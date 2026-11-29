package continuity

import (
	"errors"
	"fmt"
	"math"
	"time"
)

const (
	// ClockCorrectionThreshold is the skew that requires a guest wall-clock step.
	ClockCorrectionThreshold = 250 * time.Millisecond
	// ClockTargetTolerance is the maximum verified host-to-guest wall-clock error.
	ClockTargetTolerance = time.Second

	maxProbeWallDiscontinuity = 10 * time.Millisecond
)

var (
	// ErrDelayedClockSample indicates that a probe exceeded its round-trip bound.
	ErrDelayedClockSample = errors.New("clock sample round trip is too long")
	// ErrHostClockChanged indicates that host realtime changed during a probe.
	ErrHostClockChanged = errors.New("host realtime changed during clock probe")
)

// ClockProbe contains one host-to-guest time exchange.
// MonotonicRoundTrip must come from explicit host monotonic readings around it.
type ClockProbe struct {
	HostSentAt         time.Time
	GuestSampledAt     time.Time
	HostReceivedAt     time.Time
	MonotonicRoundTrip time.Duration
}

// ClockPolicy bounds a host-to-guest time exchange.
type ClockPolicy struct {
	MaxRoundTrip        time.Duration
	CorrectionThreshold time.Duration
	TargetTolerance     time.Duration
}

// ClockPlan is the host-side result of one bounded time exchange.
type ClockPlan struct {
	HostMidpoint time.Time
	RoundTrip    time.Duration
	Uncertainty  time.Duration
	Offset       time.Duration
	Correct      bool
	WithinTarget bool
}

// PlanClockCorrection validates a probe and estimates host minus guest time.
func PlanClockCorrection(probe ClockProbe, policy ClockPolicy) (ClockPlan, error) {
	if err := validateClockPolicy(policy); err != nil {
		return ClockPlan{}, err
	}

	if probe.HostSentAt.IsZero() ||
		probe.GuestSampledAt.IsZero() ||
		probe.HostReceivedAt.IsZero() {
		return ClockPlan{}, errors.New("clock probe contains a zero timestamp")
	}

	roundTrip := probe.MonotonicRoundTrip
	if roundTrip <= 0 {
		return ClockPlan{}, errors.New("clock probe monotonic round trip must be positive")
	}

	if roundTrip > policy.MaxRoundTrip {
		return ClockPlan{}, fmt.Errorf(
			"%w: %s exceeds %s",
			ErrDelayedClockSample,
			roundTrip,
			policy.MaxRoundTrip,
		)
	}

	wallElapsed := probe.HostReceivedAt.Round(0).Sub(probe.HostSentAt.Round(0))

	wallDivergence, err := validateProbeElapsed(roundTrip, wallElapsed)
	if err != nil {
		return ClockPlan{}, err
	}

	hostMidpoint := probe.HostSentAt.Add(roundTrip / 2)
	offset := hostMidpoint.Sub(probe.GuestSampledAt)
	magnitude := durationMagnitude(offset)
	uncertainty := durationSumSaturating(
		roundTrip/2+roundTrip%2,
		wallDivergence,
	)
	worstMagnitude := durationSumSaturating(magnitude, uncertainty)

	return ClockPlan{
		HostMidpoint: hostMidpoint,
		RoundTrip:    roundTrip,
		Uncertainty:  uncertainty,
		Offset:       offset,
		Correct:      worstMagnitude > ClockCorrectionThreshold,
		WithinTarget: worstMagnitude <= ClockTargetTolerance,
	}, nil
}

func validateClockPolicy(policy ClockPolicy) error {
	if policy.MaxRoundTrip <= 0 {
		return errors.New("maximum clock round trip must be positive")
	}

	if policy.CorrectionThreshold != ClockCorrectionThreshold {
		return fmt.Errorf(
			"clock correction threshold must be %s",
			ClockCorrectionThreshold,
		)
	}

	if policy.TargetTolerance != ClockTargetTolerance {
		return fmt.Errorf("clock target tolerance must be %s", ClockTargetTolerance)
	}

	if policy.MaxRoundTrip > ClockTargetTolerance {
		return errors.New("maximum clock round trip exceeds target tolerance")
	}

	return nil
}

func durationMagnitude(value time.Duration) time.Duration {
	if value >= 0 {
		return value
	}

	if value == time.Duration(math.MinInt64) {
		return time.Duration(math.MaxInt64)
	}

	return -value
}

func validateProbeElapsed(
	roundTrip time.Duration,
	wallElapsed time.Duration,
) (time.Duration, error) {
	divergence := durationDistance(roundTrip, wallElapsed)
	if divergence > maxProbeWallDiscontinuity {
		return 0, fmt.Errorf(
			"%w: monotonic elapsed %s, wall elapsed %s",
			ErrHostClockChanged,
			roundTrip,
			wallElapsed,
		)
	}

	return divergence, nil
}

func durationDistance(left, right time.Duration) time.Duration {
	if left >= right {
		if right < 0 && left > time.Duration(math.MaxInt64)+right {
			return time.Duration(math.MaxInt64)
		}

		return left - right
	}

	if left < 0 && right > time.Duration(math.MaxInt64)+left {
		return time.Duration(math.MaxInt64)
	}

	return right - left
}

func durationSumSaturating(left, right time.Duration) time.Duration {
	if left < 0 || right < 0 {
		return 0
	}

	if left > time.Duration(math.MaxInt64)-right {
		return time.Duration(math.MaxInt64)
	}

	return left + right
}
