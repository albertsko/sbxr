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
		CorrectionThreshold: 250 * time.Millisecond,
		TargetTolerance:     time.Second,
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
				HostSentAt:     base,
				GuestSampledAt: base.Add(40 * time.Millisecond),
				HostReceivedAt: base.Add(100 * time.Millisecond),
			},
			wantOffset: 10 * time.Millisecond,
			wantTarget: true,
		},
		{
			name: "guest behind",
			probe: ClockProbe{
				HostSentAt:     base,
				GuestSampledAt: base.Add(-450 * time.Millisecond),
				HostReceivedAt: base.Add(100 * time.Millisecond),
			},
			wantOffset:  500 * time.Millisecond,
			wantCorrect: true,
			wantTarget:  true,
		},
		{
			name: "guest ahead",
			probe: ClockProbe{
				HostSentAt:     base,
				GuestSampledAt: base.Add(2*time.Second + 50*time.Millisecond),
				HostReceivedAt: base.Add(100 * time.Millisecond),
			},
			wantOffset:  -2 * time.Second,
			wantCorrect: true,
		},
		{
			name: "delayed",
			probe: ClockProbe{
				HostSentAt:     base,
				GuestSampledAt: base,
				HostReceivedAt: base.Add(101 * time.Millisecond),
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
		HostSentAt:     base,
		GuestSampledAt: base,
		HostReceivedAt: base,
	}
	validPolicy := ClockPolicy{
		MaxRoundTrip:        time.Second,
		CorrectionThreshold: 250 * time.Millisecond,
		TargetTolerance:     time.Second,
	}
	tests := []struct {
		name   string
		probe  ClockProbe
		policy ClockPolicy
	}{
		{name: "zero timestamp", probe: ClockProbe{}, policy: validPolicy},
		{
			name: "receipt before send",
			probe: ClockProbe{
				HostSentAt:     base,
				GuestSampledAt: base,
				HostReceivedAt: base.Add(-time.Nanosecond),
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
