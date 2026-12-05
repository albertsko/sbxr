package daemon

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/host/network/continuity"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/logging"
)

// Lifecycle transitions register hosts without making resolver polling wait for a host boot lock.
func (d *effectiveDNS) setRunning(actor *host, running bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if running {
		d.running[actor] = struct{}{}
	} else {
		delete(d.running, actor)
	}
}

func (d *effectiveDNS) refreshRunning(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if len(d.running) == 0 || d.suspended {
		return nil
	}

	return d.refreshLocked(ctx)
}

func (d *effectiveDNS) runContinuity(
	ctx context.Context,
	daemon *Daemon,
	apply func(context.Context, *host, idle.ContinuityKind),
) {
	events := make(chan nativePowerEvent)

	var workers sync.WaitGroup

	workers.Go(func() {
		err := watchNativePower(ctx, func(event nativePowerEvent) {
			select {
			case events <- event:
			case <-ctx.Done():
			}
		})
		if ctx.Err() == nil {
			daemon.logger.WarnContext(ctx, "native power notifications stopped", logging.Err(err))

			select {
			case events <- nativeCoverageLost:
			case <-ctx.Done():
			}
		}
	})

	workers.Go(func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := d.refreshRunning(ctx); err != nil {
					daemon.logger.WarnContext(ctx, "refresh running VM DNS", logging.Err(err))
				}
			}
		}
	})
	defer workers.Wait()

	d.processPower(ctx, daemon, events, apply)
}

func (d *effectiveDNS) processPower(
	ctx context.Context,
	daemon *Daemon,
	events <-chan nativePowerEvent,
	apply func(context.Context, *host, idle.ContinuityKind),
) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	resumeSignals, stopSignals := continuityResumeSignals()
	defer stopSignals()

	var previous *continuity.ClockSample

	resume := func() {
		previous = nil

		d.handleContinuity(ctx, daemon, idle.ContinuityResume, apply)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-resumeSignals:
			resume()
		case event := <-events:
			switch event {
			case nativeSuspend:
				if sample, err := readContinuityClocks(); err == nil {
					previous = &sample
				}

				d.handleContinuity(ctx, daemon, idle.ContinuitySuspend, apply)
			case nativeResume, nativeRefresh:
				resume()
			case nativeCoverageLost:
				daemon.logger.WarnContext(ctx, "native power coverage degraded")
				d.handleContinuity(ctx, daemon, idle.ContinuityCoverageLost, apply)
			}
		case <-ticker.C:
			d.mu.Lock()
			needed := len(d.running) > 0 || d.suspended
			d.mu.Unlock()

			if !needed {
				previous = nil
				continue
			}

			current, err := readContinuityClocks()
			if err == nil && previous != nil {
				var detected bool

				_, detected, err = continuity.DetectSuspendGap(*previous, current, 250*time.Millisecond)
				if detected {
					d.handleContinuity(ctx, daemon, idle.ContinuityGap, apply)
				}
			}

			if err != nil {
				daemon.logger.WarnContext(ctx, "suspend gap detection degraded", logging.Err(err))
				d.handleContinuity(ctx, daemon, idle.ContinuityCoverageLost, apply)

				previous = nil

				continue
			}

			previous = &current
		}
	}
}

func (d *effectiveDNS) handleContinuity(
	ctx context.Context,
	daemon *Daemon,
	kind idle.ContinuityKind,
	apply func(context.Context, *host, idle.ContinuityKind),
) {
	d.mu.Lock()

	_, _, err := d.tracker.MarkUnavailable()
	if kind == idle.ContinuityGap && d.suspended {
		kind = idle.ContinuityResume // The monotonic pair proves a missed wake.
	}

	switch kind {
	case idle.ContinuitySuspend:
		d.suspended = true
	case idle.ContinuityResume, idle.ContinuityGap:
		d.suspended = false
	case idle.ContinuityCoverageLost, idle.ContinuityResolverChanged:
	}

	hosts := slices.Collect(maps.Keys(d.running))
	if !d.suspended && len(hosts) != 0 {
		err = errors.Join(err, d.refreshLocked(ctx))
	}
	d.mu.Unlock()

	if err != nil {
		daemon.logger.WarnContext(ctx, "refresh DNS after power event", logging.Err(err))
	}

	var workers sync.WaitGroup
	for _, actor := range hosts {
		workers.Go(func() { apply(ctx, actor, kind) })
	}

	workers.Wait()
}
