package daemon

import (
	"sync"

	"github.com/albertsko/sbxr/internal/local/idle"
)

// Each network keeps its own tracker. The persistent Docker listener follows
// the demand tracker, including while the next VM has not started yet.
type admission struct {
	mu     sync.Mutex
	epoch  idle.RuntimeEpoch
	demand *idle.Tracker
	paused bool
}

func (gate *admission) tracker() *idle.Tracker {
	gate.mu.Lock()
	defer gate.mu.Unlock()

	return gate.trackerLocked()
}

func (gate *admission) trackerLocked() *idle.Tracker {
	if gate.demand == nil {
		gate.epoch++

		gate.demand = idle.NewTracker()
		if err := gate.demand.Open(gate.epoch); err != nil {
			panic("exhausted host runtime epochs")
		}
	}

	return gate.demand
}

func (gate *admission) retire() {
	gate.mu.Lock()
	defer gate.mu.Unlock()

	if gate.demand != nil {
		gate.demand.Close(gate.epoch)
		gate.demand = nil
	}
}

func (gate *admission) acquire(name string) func() {
	gate.mu.Lock()
	defer gate.mu.Unlock()

	if gate.paused {
		return nil
	}

	return acquireActivity(gate.trackerLocked(), name)
}

func (gate *admission) acquireRuntime(tracker *idle.Tracker, name string) func() {
	gate.mu.Lock()
	defer gate.mu.Unlock()

	if gate.paused || gate.demand != tracker {
		return nil
	}

	return acquireActivity(tracker, name)
}

func (gate *admission) pause(paused bool) {
	gate.mu.Lock()
	defer gate.mu.Unlock()

	gate.paused = paused
}

func acquireActivity(tracker *idle.Tracker, name string) func() {
	kind, err := idle.KindString(name)
	if err != nil {
		return nil
	}

	lease, err := tracker.Acquire(kind)
	if err != nil {
		return nil
	}

	return func() { lease.Release() }
}
