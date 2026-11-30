package agent

import (
	"math"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestInventoryOnlyReleaseStartsFullIdleInterval(t *testing.T) {
	t.Parallel()
	start := time.Unix(100, 0)
	const timeout = 10 * time.Second
	model, err := idle.NewLifecycleState(timeout)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(input idle.LifecycleInput) {
		t.Helper()
		result, err := idle.Transition(model, input)
		if err != nil {
			t.Fatal(err)
		}
		model = result.State
	}
	apply(idle.LifecycleInput{At: start, Event: idle.EventRuntimeReady, RuntimeEpoch: 1, ConfigRevision: 1,
		Host: idle.AdmissionSnapshot{RuntimeEpoch: 1, Accepting: true, Complete: true}})
	guest := func(at time.Time, sequence uint64, connections uint32) {
		apply(idle.LifecycleInput{At: at, Event: idle.EventGuestSnapshot, Guest: idle.ActivitySnapshot{
			RuntimeEpoch: 1, BootID: "boot", ObserverEpoch: 1, Sequence: idle.MutationSequence(sequence),
			Complete: true, Counts: idle.ActivityCounts{GuestDockerConnections: connections},
		}})
	}
	var sequence observationSequence
	sample := observationSample{proxy: 105, counts: guestapi.GuestCounts{Connections: 1}, complete: true}
	old := mustPublishSequence(t, &sequence, 1, sample)
	guest(start, old, 1)
	released := start.Add(6 * time.Second)
	sample.counts.Connections = 0

	// The old producer reused its wire sequence here. Rejection must not
	// refresh the last accepted sample or admit this inconsistent proof.
	guest(released, old, 0)
	if model.Reason != idle.ReasonSequenceRegression || !model.Guest.ReceivedAt.Equal(start) {
		t.Fatal("host accepted changed counts for the old sequence")
	}
	fresh := mustPublishSequence(t, &sequence, 1, sample)
	guest(released, fresh, 0)
	if model.Phase != idle.PhaseCountdown || !model.QuietSince.Equal(released) || !model.Deadline.Equal(released.Add(timeout)) {
		t.Fatal("new inventory did not start a full quiet interval")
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
