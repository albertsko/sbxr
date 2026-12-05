package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func (actor *host) idleEventLocked(input idle.LifecycleInput) idle.LifecycleResult {
	if input.At.IsZero() {
		input.At = time.Now()
	}

	next, err := idle.Transition(actor.idleState, input)
	if err != nil {
		const logKeyEvent = "event"
		actor.logger.ErrorContext(actor.ctx, "invalid idle transition", slog.String(logKeyEvent, input.Event.String()))

		return idle.LifecycleResult{
			State:   actor.idleState,
			Effect:  idle.EffectNone,
			Prepare: idle.PrepareRequest{},
			Fence:   idle.Fence{},
		}
	}

	startedCountdown := newCountdown(actor.idleState, next.State)
	actor.idleState = next.State
	actor.transition.Store(uint64(next.State.TransitionID))

	if startedCountdown && actor.daemon != nil && actor.control.BootID != "" {
		go actor.dropCleanCache(actor.control)
	}

	if next.Effect == idle.EffectPrepareIdleStop {
		go actor.prepareStop(next.Prepare, actor.control, actor.admission.tracker())
	}

	return next
}

func newCountdown(previous, next idle.LifecycleState) bool {
	return next.Phase == idle.PhaseCountdown && !next.QuietSince.IsZero() &&
		(previous.Phase != idle.PhaseCountdown || !next.QuietSince.Equal(previous.QuietSince))
}

func (actor *host) dropCleanCache(binding bootControl) {
	client := guestclient.New(actor.agentSocket())
	if err := client.DropCleanCache(actor.ctx, binding.BootID, binding.Token); err != nil {
		actor.logger.DebugContext(actor.ctx, "guest cache advisory unavailable")
	}
}

func (actor *host) idleStatusLocked() api.IdleStatus {
	model := actor.idleState
	if model.Lifecycle == idle.LifecycleRunning {
		// Read current host lifetimes but never probe the guest for status.
		input := newIdleEvent(idle.EventHostSnapshot)
		input.At, input.Host = time.Now(), actor.admission.tracker().Snapshot()

		next, err := idle.Transition(model, input)
		if err == nil {
			model = next.State
		}
	}

	snapshot := model.Status()

	var status api.IdleStatus

	status.Phase, status.Reason = snapshot.Phase.String(), snapshot.Reason.String()
	if actor.lifecycle == api.HostStateRunning && snapshot.Phase == idle.PhaseOff {
		status.Phase, status.Reason = "unknown", "not_ready"
	}

	for _, count := range snapshot.Counts.Nonzero() {
		status.Activity = append(status.Activity, api.Activity{Kind: count.Kind.String(), Count: count.Count})
	}

	if snapshot.Phase == idle.PhaseCountdown {
		status.RemainingMS = new(max(0, time.Until(snapshot.Deadline).Milliseconds()))
		status.Deadline = new(snapshot.Deadline.UTC())
	}

	if !snapshot.LastWakeAt.IsZero() {
		status.LastWakeAt = new(snapshot.LastWakeAt.UTC())
		status.LastWakeDurationMS = new(snapshot.LastWakeDuration.Milliseconds())
	}

	if snapshot.LastWakeOutcome != idle.AttemptOutcomeNone {
		status.LastAttempt = new(snapshot.LastWakeOutcome.String())
	}

	return status
}

func (actor *host) observeGuest() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-actor.ctx.Done():
			return
		case <-ticker.C:
			actor.checkGuestClock(actor.ctx)
			actor.pollGuest()
		}
	}
}

func (actor *host) pollGuest() {
	actor.mu.Lock()
	if actor.closed || actor.lifecycle != api.HostStateRunning || actor.control.BootID == "" || actor.power.blocked {
		actor.mu.Unlock()
		return
	}

	binding := actor.control
	tracker := actor.admission.tracker()
	epoch := tracker.Snapshot().RuntimeEpoch
	actor.mu.Unlock()

	ctx, cancel := context.WithTimeout(actor.ctx, time.Second)
	observation, err := guestclient.New(actor.agentSocket()).Activity(ctx)
	at := time.Now()

	cancel()

	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.closed || actor.lifecycle != api.HostStateRunning || binding != actor.control ||
		tracker != actor.admission.tracker() ||
		actor.power.blocked {
		return
	}

	var snapshot idle.ActivitySnapshot

	snapshot.ReceivedAt, snapshot.RuntimeEpoch, snapshot.BootID, snapshot.Reason =
		at, epoch, binding.BootID, idle.ReasonGuestUnavailable
	if err == nil {
		snapshot = guestObservation(observation, binding.BootID, epoch, at)
	}

	actor.pollIdleHostLocked(tracker.Snapshot())

	guestInput := newIdleEvent(idle.EventGuestSnapshot)
	guestInput.Guest = snapshot
	actor.idleEventLocked(guestInput)

	timer := newIdleEvent(idle.EventTimerFired)
	timer.TimerEpoch = actor.idleState.TimerEpoch
	actor.idleEventLocked(timer)
}

func guestObservation(
	value guestapi.GuestActivity,
	bootID string,
	epoch idle.RuntimeEpoch,
	at time.Time,
) idle.ActivitySnapshot {
	snapshot := idle.ActivitySnapshot{
		ReceivedAt: at, RuntimeEpoch: epoch, BootID: value.BootID,
		ObserverEpoch: idle.ObserverEpoch(value.ObserverEpoch), Sequence: idle.MutationSequence(value.Sequence),
		Reason: idle.ReasonNone, Complete: false,
		Counts: idle.ActivityCounts{
			GuestDockerConnections: value.Counts.Connections,
			Builds:                 value.Counts.Builds,
			Containers:             value.Counts.Containers,
			Exec:                   value.Counts.Exec,
			Attach:                 value.Counts.Attach,
			BuildKitSessions:       value.Counts.BuildKitSessions,
			HostShell:              value.Counts.HostShell,
			DockerConnections:      0,
			PublishedTCP:           0,
			PublishedUDP:           0,
			EgressTCP:              0,
			EgressUDP:              0,
			DNSQueries:             0,
			HostRPC:                0,
		},
	}
	switch {
	case value.Version != guestapi.ActivityVersion:
		snapshot.Reason = idle.ReasonGuestUnsupported
	case bootID != value.BootID:
		snapshot.Reason = idle.ReasonIdentityMismatch
	case !value.Complete:
		snapshot.Reason = idle.ReasonGuestIncomplete
	default:
		snapshot.Complete = true
	}

	return snapshot
}
