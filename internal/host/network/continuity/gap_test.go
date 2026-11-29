package continuity

import (
	"testing"
	"time"
)

func TestDetectSuspendGap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		previous  ClockSample
		current   ClockSample
		minimum   time.Duration
		wantGap   SuspendGap
		wantFound bool
		wantErr   bool
	}{
		{
			name: "suspend gap",
			previous: ClockSample{
				Continuous:  10 * time.Second,
				Awake:       9 * time.Second,
				Uncertainty: 0,
			},
			current: ClockSample{
				Continuous:  25 * time.Second,
				Awake:       14 * time.Second,
				Uncertainty: 0,
			},
			minimum: 2 * time.Second,
			wantGap: SuspendGap{
				ContinuousElapsed: 15 * time.Second,
				AwakeElapsed:      5 * time.Second,
				Suspended:         10 * time.Second,
				Uncertainty:       0,
			},
			wantFound: true,
		},
		{
			name: "ordinary runtime",
			previous: ClockSample{
				Continuous:  10 * time.Second,
				Awake:       9 * time.Second,
				Uncertainty: 0,
			},
			current: ClockSample{
				Continuous:  15 * time.Second,
				Awake:       14 * time.Second,
				Uncertainty: 0,
			},
			minimum: time.Second,
			wantGap: SuspendGap{
				ContinuousElapsed: 5 * time.Second,
				AwakeElapsed:      5 * time.Second,
				Suspended:         0,
				Uncertainty:       0,
			},
		},
		{
			name: "small read skew",
			previous: ClockSample{
				Continuous:  10 * time.Second,
				Awake:       10 * time.Second,
				Uncertainty: 0,
			},
			current: ClockSample{
				Continuous:  15 * time.Second,
				Awake:       15*time.Second + time.Millisecond,
				Uncertainty: time.Millisecond,
			},
			minimum: time.Second,
			wantGap: SuspendGap{
				ContinuousElapsed: 5 * time.Second,
				AwakeElapsed:      5*time.Second + time.Millisecond,
				Suspended:         0,
				Uncertainty:       time.Millisecond,
			},
		},
		{
			name: "uncertainty crosses threshold",
			previous: ClockSample{
				Continuous:  10 * time.Second,
				Awake:       10 * time.Second,
				Uncertainty: 100 * time.Millisecond,
			},
			current: ClockSample{
				Continuous:  12 * time.Second,
				Awake:       11 * time.Second,
				Uncertainty: 100 * time.Millisecond,
			},
			minimum: 900 * time.Millisecond,
			wantGap: SuspendGap{
				ContinuousElapsed: 2 * time.Second,
				AwakeElapsed:      time.Second,
				Suspended:         time.Second,
				Uncertainty:       200 * time.Millisecond,
			},
		},
		{
			name: "regression",
			previous: ClockSample{
				Continuous:  10 * time.Second,
				Awake:       10 * time.Second,
				Uncertainty: 0,
			},
			current: ClockSample{
				Continuous:  9 * time.Second,
				Awake:       11 * time.Second,
				Uncertainty: 0,
			},
			minimum: time.Second,
			wantErr: true,
		},
		{
			name: "large inconsistent advance",
			previous: ClockSample{
				Continuous:  10 * time.Second,
				Awake:       10 * time.Second,
				Uncertainty: 0,
			},
			current: ClockSample{
				Continuous:  11 * time.Second,
				Awake:       13 * time.Second,
				Uncertainty: 0,
			},
			minimum: time.Second,
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			gotGap, gotFound, err := DetectSuspendGap(
				test.previous,
				test.current,
				test.minimum,
			)
			if (err != nil) != test.wantErr {
				t.Fatalf("DetectSuspendGap() error = %v, wantErr %t", err, test.wantErr)
			}

			if gotGap != test.wantGap {
				t.Errorf("DetectSuspendGap() gap = %+v, want %+v", gotGap, test.wantGap)
			}

			if gotFound != test.wantFound {
				t.Errorf("DetectSuspendGap() found = %t, want %t", gotFound, test.wantFound)
			}
		})
	}
}
