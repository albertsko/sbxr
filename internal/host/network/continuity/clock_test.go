package continuity

import (
	"errors"
	"testing"
	"time"
)

func TestPlanClockCorrection(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)
	policy := ClockPolicy{
		MaxRoundTrip:        100 * time.Millisecond,
		CorrectionThreshold: ClockCorrectionThreshold,
		TargetTolerance:     ClockTargetTolerance,
	}
	tests := []struct {
		name        string
		probe       ClockProbe
		wantOffset  time.Duration
		wantCorrect bool
		wantTarget  bool
		wantDelayed bool
	}{
		{
			name: "within correction threshold",
			probe: ClockProbe{
				HostSentAt:         base,
				GuestSampledAt:     base.Add(40 * time.Millisecond),
				HostReceivedAt:     base.Add(100 * time.Millisecond),
				MonotonicRoundTrip: 100 * time.Millisecond,
			},
			wantOffset: 10 * time.Millisecond,
			wantTarget: true,
		},
		{
			name: "guest behind",
			probe: ClockProbe{
				HostSentAt:         base,
				GuestSampledAt:     base.Add(-450 * time.Millisecond),
				HostReceivedAt:     base.Add(100 * time.Millisecond),
				MonotonicRoundTrip: 100 * time.Millisecond,
			},
			wantOffset:  500 * time.Millisecond,
			wantCorrect: true,
			wantTarget:  true,
		},
		{
			name: "guest ahead",
			probe: ClockProbe{
				HostSentAt:         base,
				GuestSampledAt:     base.Add(2*time.Second + 50*time.Millisecond),
				HostReceivedAt:     base.Add(100 * time.Millisecond),
				MonotonicRoundTrip: 100 * time.Millisecond,
			},
			wantOffset:  -2 * time.Second,
			wantCorrect: true,
		},
		{
			name: "target includes network uncertainty",
			probe: ClockProbe{
				HostSentAt:         base,
				GuestSampledAt:     base.Add(-940 * time.Millisecond),
				HostReceivedAt:     base.Add(100 * time.Millisecond),
				MonotonicRoundTrip: 100 * time.Millisecond,
			},
			wantOffset:  990 * time.Millisecond,
			wantCorrect: true,
		},
		{
			name: "correction threshold includes network uncertainty",
			probe: ClockProbe{
				HostSentAt:         base,
				GuestSampledAt:     base.Add(-190 * time.Millisecond),
				HostReceivedAt:     base.Add(100 * time.Millisecond),
				MonotonicRoundTrip: 100 * time.Millisecond,
			},
			wantOffset:  240 * time.Millisecond,
			wantCorrect: true,
			wantTarget:  true,
		},
		{
			name: "delayed",
			probe: ClockProbe{
				HostSentAt:         base,
				GuestSampledAt:     base,
				HostReceivedAt:     base.Add(101 * time.Millisecond),
				MonotonicRoundTrip: 101 * time.Millisecond,
			},
			wantDelayed: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			plan, err := PlanClockCorrection(test.probe, policy)
			if errors.Is(err, ErrDelayedClockSample) != test.wantDelayed {
				t.Fatalf("PlanClockCorrection() error = %v, wantDelayed %t", err, test.wantDelayed)
			}

			if err != nil {
				return
			}

			if plan.Offset != test.wantOffset {
				t.Errorf("offset = %s, want %s", plan.Offset, test.wantOffset)
			}

			if plan.Uncertainty != plan.RoundTrip/2+plan.RoundTrip%2 {
				t.Errorf("uncertainty = %s, want half RTT", plan.Uncertainty)
			}

			if plan.Correct != test.wantCorrect {
				t.Errorf("correct = %t, want %t", plan.Correct, test.wantCorrect)
			}

			if plan.WithinTarget != test.wantTarget {
				t.Errorf("within target = %t, want %t", plan.WithinTarget, test.wantTarget)
			}
		})
	}
}

func TestPlanClockCorrectionRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)
	validProbe := ClockProbe{
		HostSentAt:         base,
		GuestSampledAt:     base,
		HostReceivedAt:     base.Add(time.Nanosecond),
		MonotonicRoundTrip: time.Nanosecond,
	}
	validPolicy := ClockPolicy{
		MaxRoundTrip:        time.Second,
		CorrectionThreshold: ClockCorrectionThreshold,
		TargetTolerance:     ClockTargetTolerance,
	}
	tests := []struct {
		name   string
		probe  ClockProbe
		policy ClockPolicy
	}{
		{name: "zero timestamp", probe: ClockProbe{}, policy: validPolicy},
		{
			name: "backward realtime step",
			probe: ClockProbe{
				HostSentAt:         base,
				GuestSampledAt:     base,
				HostReceivedAt:     base.Add(-time.Nanosecond),
				MonotonicRoundTrip: 100 * time.Millisecond,
			},
			policy: validPolicy,
		},
		{
			name: "missing monotonic round trip",
			probe: ClockProbe{
				HostSentAt:     base,
				GuestSampledAt: base,
				HostReceivedAt: base,
			},
			policy: validPolicy,
		},
		{
			name:   "zero round-trip bound",
			probe:  validProbe,
			policy: ClockPolicy{},
		},
		{
			name:  "threshold exceeds target",
			probe: validProbe,
			policy: ClockPolicy{
				MaxRoundTrip:        time.Second,
				CorrectionThreshold: 2 * time.Second,
				TargetTolerance:     time.Second,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if _, err := PlanClockCorrection(test.probe, test.policy); err == nil {
				t.Fatal("PlanClockCorrection() succeeded, want an error")
			}
		})
	}
}

func TestValidateProbeElapsedRejectsRealtimeStep(t *testing.T) {
	t.Parallel()

	divergence, err := validateProbeElapsed(100*time.Millisecond, 105*time.Millisecond)
	if err != nil {
		t.Fatalf("small wall-clock divergence error = %v", err)
	}

	if divergence != 5*time.Millisecond {
		t.Errorf("small wall-clock divergence = %s, want 5ms", divergence)
	}

	_, err = validateProbeElapsed(100*time.Millisecond, 200*time.Millisecond)
	if !errors.Is(err, ErrHostClockChanged) {
		t.Fatalf("large wall-clock divergence error = %v, want ErrHostClockChanged", err)
	}
}

func TestPlanClockCorrectionIncludesWallDivergenceInUncertainty(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)

	plan, err := PlanClockCorrection(ClockProbe{
		HostSentAt:         base,
		GuestSampledAt:     base,
		HostReceivedAt:     base.Add(105 * time.Millisecond),
		MonotonicRoundTrip: 100 * time.Millisecond,
	}, ClockPolicy{
		MaxRoundTrip:        100 * time.Millisecond,
		CorrectionThreshold: ClockCorrectionThreshold,
		TargetTolerance:     ClockTargetTolerance,
	})
	if err != nil {
		t.Fatal(err)
	}

	if plan.Uncertainty != 55*time.Millisecond {
		t.Errorf("uncertainty = %s, want 55ms", plan.Uncertainty)
	}
}
