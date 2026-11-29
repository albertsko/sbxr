package idle

import (
	"errors"
	"math"
	"testing"
)

func TestTrackerSequenceOverflow(t *testing.T) {
	t.Parallel()

	tracker := NewTracker()
	if err := tracker.Open(1); err != nil {
		t.Fatal(err)
	}

	tracker.sequence = MutationSequence(math.MaxUint64)

	if _, err := tracker.Acquire(KindContainers); !errors.Is(err, ErrCounterOverflow) {
		t.Fatalf("Acquire() error = %v, want counter overflow", err)
	}

	snapshot := tracker.Snapshot()
	if snapshot.Complete {
		t.Fatal("overflowed tracker is complete")
	}

	if snapshot.Reason != ReasonCounterOverflow {
		t.Fatalf("overflow reason = %s, want %s", snapshot.Reason, ReasonCounterOverflow)
	}

	if !snapshot.Counts.Empty() {
		t.Fatalf("overflow counts = %+v, want empty", snapshot.Counts)
	}
}

func TestTrackerCountOverflow(t *testing.T) {
	t.Parallel()

	tracker := NewTracker()
	if err := tracker.Open(1); err != nil {
		t.Fatal(err)
	}

	tracker.counts.Builds = math.MaxUint32

	if _, err := tracker.Acquire(KindBuilds); !errors.Is(err, ErrCounterOverflow) {
		t.Fatalf("Acquire() error = %v, want counter overflow", err)
	}

	snapshot := tracker.Snapshot()
	if snapshot.Counts.Builds != math.MaxUint32 {
		t.Fatalf("build count = %d, want max uint32", snapshot.Counts.Builds)
	}

	if snapshot.Reason != ReasonCounterOverflow {
		t.Fatalf("overflow reason = %s, want %s", snapshot.Reason, ReasonCounterOverflow)
	}
}
