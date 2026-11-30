//go:build !sbxr_e2e

package daemon

import "testing"

func TestContinuityResumeSignalDisabled(t *testing.T) {
	t.Parallel()

	events, stop := continuityResumeSignals()
	defer stop()

	if events != nil {
		t.Fatal("production daemon enabled the test resume signal")
	}
}
