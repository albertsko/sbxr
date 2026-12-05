package daemon

import (
	"context"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/proto/api"
)

type hostPower struct {
	revision   uint64
	suspended  bool
	blocked    bool
	invalidate bool
	nextCheck  time.Time
}

func (actor *host) clearPowerLocked() {
	if actor.daemon.dns != nil {
		actor.daemon.dns.setRunning(actor, false)
	}

	actor.power = hostPower{
		revision:   actor.power.revision + 1,
		suspended:  false,
		blocked:    false,
		invalidate: false,
		nextCheck:  time.Time{},
	}
	actor.admission.resume()
}

func applyPowerEvent(ctx context.Context, actor *host, kind idle.ContinuityKind) {
	actor.mu.Lock()
	if actor.closed || actor.lifecycle != api.HostStateRunning || !actor.vm.DesiredRunning {
		actor.mu.Unlock()
		return
	}

	now := time.Now()
	actor.power.revision++
	actor.pauseForClockLocked()
	actor.idleEventLocked(continuityInput(kind, now))

	switch kind {
	case idle.ContinuitySuspend:
		actor.power.suspended = true
	case idle.ContinuityResume, idle.ContinuityGap:
		actor.power.suspended = false
	case idle.ContinuityCoverageLost, idle.ContinuityResolverChanged:
		// Neither establishes that the host resumed.
	}

	actor.power.invalidate = true
	actor.power.nextCheck = time.Time{}
	actor.mu.Unlock()

	if kind == idle.ContinuityResume {
		testBoundary(actor.paths.Dir, "resume_check")
	}

	actor.checkGuestClock(ctx)
}

func (actor *host) pauseForClockLocked() {
	actor.power.blocked = true
	// Even before boot binding, a running network belongs to a spawned or verified adopted worker.
	actor.admission.pauseRuntime(
		actor.lifecycle == api.HostStateRunning && actor.network != nil && actor.vm.DesiredRunning,
	)
}

func (actor *host) checkGuestClock(ctx context.Context) {
	actor.mu.Lock()

	now := time.Now()
	if actor.closed || actor.lifecycle != api.HostStateRunning || !actor.vm.DesiredRunning ||
		now.Before(actor.power.nextCheck) {
		actor.mu.Unlock()
		return
	}

	if actor.power.invalidate {
		if err := actor.invalidateContinuityCredentialsLocked(); err != nil {
			actor.logger.WarnContext(ctx, "credential invalidation failed after power change")
			actor.mu.Unlock()

			return
		}

		actor.power.invalidate = false
	}

	if actor.power.suspended || actor.control.BootID == "" {
		actor.mu.Unlock()
		return
	}

	binding, generation, revision := actor.control, actor.vm.Generation, actor.power.revision
	actor.power.nextCheck = now.Add(10 * time.Second)
	actor.mu.Unlock()

	checkCtx, cancel := context.WithTimeout(ctx, time.Second)
	err := guestclient.New(actor.agentSocket()).SyncClock(checkCtx, binding.BootID, binding.Token)

	cancel()
	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.closed || actor.lifecycle != api.HostStateRunning || actor.vm.Generation != generation ||
		actor.control != binding ||
		actor.power.revision != revision {
		return
	}

	if err != nil {
		actor.power.revision++
		actor.pauseForClockLocked()
		actor.power.nextCheck = time.Now().Add(time.Second)
		actor.idleEventLocked(continuityInput(idle.ContinuityGap, time.Now()))
		actor.logger.WarnContext(ctx, "guest clock unavailable; new admissions paused")

		return
	}

	actor.power.blocked = false
	actor.admission.resume()
}
