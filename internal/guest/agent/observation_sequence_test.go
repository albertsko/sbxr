package agent

import (
	"math"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestInventoryOnlyReleaseAdvancesGuestSequence(t *testing.T) {
	t.Parallel()

	var sequence observationSequence

	sample := observationSample{proxy: 105, counts: guestapi.GuestCounts{Connections: 1}, complete: true}
	old := mustPublishSequence(t, &sequence, 1, sample)
	sample.counts.Connections = 0

	fresh := mustPublishSequence(t, &sequence, 1, sample)
	if fresh <= old {
		t.Fatalf("inventory-only release did not advance sequence: %d -> %d", old, fresh)
	}

	if again := mustPublishSequence(t, &sequence, 1, sample); again != fresh {
		t.Fatal("polling identical inventory invalidated the fence")
	}
}

func TestObservationSequenceSignalRules(t *testing.T) {
	t.Parallel()

	var sequence observationSequence

	sample := observationSample{proxy: 6, units: 2, shells: 4, complete: true}
	first := mustPublishSequence(t, &sequence, 1, sample)

	sample.shells += 2
	if got := mustPublishSequence(t, &sequence, 1, sample); got != first+2 {
		t.Fatal("missed open/close between otherwise identical inventories")
	}

	last := sequence.value

	sample.complete = false
	if got := mustPublishSequence(t, &sequence, 1, sample); got <= last {
		t.Fatal("lost proof did not invalidate old fence")
	}

	sample.units--
	if _, err := sequence.publish(1, sample); err == nil {
		t.Fatal("source regression accepted in same epoch")
	}

	sample.units++
	if _, err := sequence.publish(1, sample); err == nil {
		t.Fatal("ambiguous history accepted without a new epoch")
	}

	mustPublishSequence(t, &sequence, 2, sample)

	if _, err := sequence.publish(1, sample); err == nil {
		t.Fatal("retired observer was allowed to publish again")
	}

	sequence.value = math.MaxUint64

	sample.counts.Exec++
	if _, err := sequence.publish(2, sample); err == nil {
		t.Fatal("aggregate sequence wrapped on inventory change")
	}
}

func mustPublishSequence(t *testing.T, s *observationSequence, epoch uint64, sample observationSample) uint64 {
	t.Helper()

	value, err := s.publish(epoch, sample)
	if err != nil {
		t.Fatal(err)
	}

	return value
}
