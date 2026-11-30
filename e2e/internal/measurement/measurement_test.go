package measurement_test

import (
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/measurement"
)

func TestMeasurementHardLimit(t *testing.T) {
	t.Parallel()

	const limit = 768 << 20
	if measurement.HardLimitBytes != limit {
		t.Fatalf("hard limit = %d bytes, want %d", measurement.HardLimitBytes, limit)
	}

	if !measurement.BelowHardLimit(limit-1) || measurement.BelowHardLimit(limit) || measurement.BelowHardLimit(limit+1) {
		t.Fatal("only growth strictly below 768 MiB may pass")
	}
}

func TestMeasurementCounterRecipes(t *testing.T) {
	t.Parallel()

	for recipe, want := range map[string]bool{"trace": true, "drop-cache": true, "order-8": true, "kernel-stream": false, "reclaim": false, "": false} {
		if got := measurement.NeedsReclaimCounters(recipe); got != want {
			t.Errorf("NeedsReclaimCounters(%q) = %t, want %t", recipe, got, want)
		}
	}
}
