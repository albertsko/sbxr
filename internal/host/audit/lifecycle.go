package audit

import "time"

// LifecycleKind identifies a single coordinator transition, not a waiter.
type LifecycleKind string

const (
	IdleStopStarted   LifecycleKind = "idle_stop_started"
	IdleStopCompleted LifecycleKind = "idle_stop_completed"
	IdleStopFailed    LifecycleKind = "idle_stop_failed"
	WakeStarted       LifecycleKind = "wake_started"
	WakeReady         LifecycleKind = "wake_ready"
	WakeFailed        LifecycleKind = "wake_failed"
)

// LifecycleReason identifies the origin of a transition.
type LifecycleReason string

const (
	IdleTimeout LifecycleReason = "idle_timeout"
	Manual      LifecycleReason = "manual"
	Recovery    LifecycleReason = "recovery"
	Demand      LifecycleReason = "demand"
)

// LifecycleOutcome is a finite transition result.
type LifecycleOutcome string

const (
	Started   LifecycleOutcome = "started"
	Completed LifecycleOutcome = "completed"
	Ready     LifecycleOutcome = "ready"
	Failed    LifecycleOutcome = "failed"
	TimedOut  LifecycleOutcome = "timed_out"
)

const maxLifecycleDuration = 24 * time.Hour

// Lifecycle is the allowlisted input for a lifecycle audit record.
type Lifecycle struct {
	Host         string
	Kind         LifecycleKind
	Attempt      uint64
	RuntimeEpoch uint64
	Reason       LifecycleReason
	Outcome      LifecycleOutcome
	Duration     time.Duration
}

// AppendLifecycle records one transition selected by the coordinator.
func (log *Log) AppendLifecycle(value Lifecycle) error {
	//nolint:exhaustruct_v5 // Lifecycle records do not carry egress or gap fields.
	event := Event{
		Host:         value.Host,
		Kind:         string(value.Kind),
		Attempt:      value.Attempt,
		RuntimeEpoch: value.RuntimeEpoch,
		Reason:       string(value.Reason),
		Outcome:      value.Outcome,
		//nolint:gosec // Clamped to one day.
		DurationMS: uint64(
			min(max(value.Duration, 0), maxLifecycleDuration).Milliseconds(),
		),
	}
	if !event.validLifecycle() {
		return errInvalidEvent
	}

	return log.Append(event)
}

func (event Event) validateLifecycle() error {
	switch LifecycleKind(event.Kind) {
	case IdleStopStarted, IdleStopCompleted, IdleStopFailed, WakeStarted, WakeReady, WakeFailed:
		if !event.validLifecycle() {
			return errInvalidEvent
		}
	default:
		if event.Attempt != 0 || event.RuntimeEpoch != 0 || event.Outcome != "" || event.DurationMS != 0 {
			return errInvalidEvent
		}
	}

	return nil
}

func (event Event) validLifecycle() bool {
	if event.Host == "" || event.Attempt == 0 || event.RuntimeEpoch == 0 ||
		event.DurationMS > uint64(maxLifecycleDuration/time.Millisecond) ||
		event.Proto != "" || event.Dst != "" || event.Name != "" || event.NameSource != "" ||
		event.Verdict != "" || event.Rule != "" || event.Generation != 0 ||
		event.Error != "" || event.Gap || event.Count > 1 {
		return false
	}

	switch LifecycleReason(event.Reason) {
	case IdleTimeout, Manual, Recovery, Demand:
	default:
		return false
	}

	switch LifecycleKind(event.Kind) {
	case IdleStopStarted, WakeStarted:
		return event.Outcome == Started
	case IdleStopCompleted:
		return event.Outcome == Completed
	case WakeReady:
		return event.Outcome == Ready
	case IdleStopFailed, WakeFailed:
		return event.Outcome == Failed || event.Outcome == TimedOut
	default:
		return false
	}
}
