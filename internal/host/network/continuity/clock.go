package continuity

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// ErrDelayedClockSample indicates that a probe exceeded its round-trip bound.
var ErrDelayedClockSample = errors.New("clock sample round trip is too long")

// ClockProbe contains one host-to-guest time exchange.
type ClockProbe struct {
	HostSentAt     time.Time
	GuestSampledAt time.Time
	HostReceivedAt time.Time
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

	if probe.HostReceivedAt.Before(probe.HostSentAt) {
		return ClockPlan{}, errors.New("clock probe receipt precedes send")
	}

	roundTrip := probe.HostReceivedAt.Sub(probe.HostSentAt)
	if roundTrip > policy.MaxRoundTrip {
		return ClockPlan{}, fmt.Errorf(
			"%w: %s exceeds %s",
			ErrDelayedClockSample,
			roundTrip,
			policy.MaxRoundTrip,
		)
	}

	hostMidpoint := probe.HostSentAt.Add(roundTrip / 2)
	offset := hostMidpoint.Sub(probe.GuestSampledAt)
	magnitude := durationMagnitude(offset)

	return ClockPlan{
		HostMidpoint: hostMidpoint,
		RoundTrip:    roundTrip,
		Offset:       offset,
		Correct:      magnitude > policy.CorrectionThreshold,
		WithinTarget: magnitude <= policy.TargetTolerance,
	}, nil
}

func validateClockPolicy(policy ClockPolicy) error {
	if policy.MaxRoundTrip <= 0 {
		return errors.New("maximum clock round trip must be positive")
	}

	if policy.CorrectionThreshold <= 0 {
		return errors.New("clock correction threshold must be positive")
	}

	if policy.TargetTolerance <= 0 {
		return errors.New("clock target tolerance must be positive")
	}

	if policy.CorrectionThreshold > policy.TargetTolerance {
		return errors.New("clock correction threshold exceeds target tolerance")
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
