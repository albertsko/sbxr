package continuity

import (
	"testing"
	"time"
)

func FuzzDetectSuspendGap(f *testing.F) {
	f.Add(int64(10), int64(10), int64(0), int64(20), int64(15), int64(0), int64(1))
	f.Add(int64(-1), int64(0), int64(0), int64(0), int64(0), int64(0), int64(1))

	f.Fuzz(func(
		t *testing.T,
		previousContinuous int64,
		previousAwake int64,
		previousUncertainty int64,
		currentContinuous int64,
		currentAwake int64,
		currentUncertainty int64,
		minimum int64,
	) {
		gap, found, err := DetectSuspendGap(
			ClockSample{
				Continuous:  time.Duration(previousContinuous),
				Awake:       time.Duration(previousAwake),
				Uncertainty: time.Duration(previousUncertainty),
			},
			ClockSample{
				Continuous:  time.Duration(currentContinuous),
				Awake:       time.Duration(currentAwake),
				Uncertainty: time.Duration(currentUncertainty),
			},
			time.Duration(minimum),
		)
		if err != nil {
			return
		}

		if gap.ContinuousElapsed < 0 ||
			gap.AwakeElapsed < 0 ||
			gap.Suspended < 0 {
			t.Fatalf("DetectSuspendGap() returned negative elapsed time: %+v", gap)
		}

		if found && gap.Suspended-gap.Uncertainty < time.Duration(minimum) {
			t.Fatalf("DetectSuspendGap() found gap %+v below minimum %d", gap, minimum)
		}
	})
}

func FuzzPlanClockCorrection(f *testing.F) {
	f.Add(int64(0), int64(100), int64(50))
	f.Add(int64(0), int64(-1), int64(0))

	f.Fuzz(func(t *testing.T, sentNanoseconds, roundTrip, guestOffset int64) {
		sent := time.Unix(0, sentNanoseconds).UTC()
		received := sent.Add(time.Duration(roundTrip))
		guest := sent.Add(time.Duration(guestOffset))
		policy := ClockPolicy{
			MaxRoundTrip:        time.Second,
			CorrectionThreshold: ClockCorrectionThreshold,
			TargetTolerance:     ClockTargetTolerance,
		}

		plan, err := PlanClockCorrection(ClockProbe{
			HostSentAt:         sent,
			GuestSampledAt:     guest,
			HostReceivedAt:     received,
			MonotonicRoundTrip: time.Duration(roundTrip),
		}, policy)
		if err != nil {
			return
		}

		if plan.RoundTrip < 0 || plan.RoundTrip > policy.MaxRoundTrip {
			t.Fatalf("PlanClockCorrection() returned invalid round trip %s", plan.RoundTrip)
		}

		worstMagnitude := durationSumSaturating(
			durationMagnitude(plan.Offset),
			plan.Uncertainty,
		)
		if plan.Correct != (worstMagnitude > policy.CorrectionThreshold) {
			t.Fatalf(
				"PlanClockCorrection() correction = %t for worst magnitude %s",
				plan.Correct,
				worstMagnitude,
			)
		}
	})
}
