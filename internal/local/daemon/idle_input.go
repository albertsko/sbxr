package daemon

import (
	"time"

	"github.com/albertsko/sbxr/internal/local/idle"
)

// The event selects which fields of LifecycleInput carry a payload.
func newIdleEvent(event idle.Event) idle.LifecycleInput {
	var input idle.LifecycleInput

	input.Event = event

	return input
}

func transitionEvent(event idle.Event, id idle.TransitionID, success bool) idle.LifecycleInput {
	input := newIdleEvent(event)
	input.TransitionID = id
	input.Succeeded = success

	return input
}

func continuityInput(kind idle.ContinuityKind, at time.Time) idle.LifecycleInput {
	input := newIdleEvent(idle.EventContinuity)
	input.At = at
	input.Continuity.Kind = kind
	input.Continuity.At = at

	return input
}

func (actor *host) runtimeOffLocked() {
	input := transitionEvent(idle.EventRuntimeOff, actor.idleState.TransitionID, true)
	input.RuntimeEpoch = actor.idleState.RuntimeEpoch
	actor.idleEventLocked(input)
}
