package dockerproxy

import (
	"context"
	"errors"
	"sync"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const eventFeedUnavailable = "event_feed_unavailable"

// One observer owns one guard. The watcher installs a session only after starting its live HTTP stream.
type replayGuard struct {
	mu      sync.Mutex
	session *replaySession
	cancel  context.CancelFunc
}

func (g *replayGuard) activate(ctx context.Context, session *replaySession, cancel context.CancelFunc, observer *activityObserver) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if _, err := session.advance(ctx); err != nil {
		return err
	}

	g.session = session
	g.cancel = cancel
	// This opens retrospective inventory checks; headers are not evidence of live delivery.
	observer.event()

	return nil
}

func (g *replayGuard) deactivate(observer *activityObserver) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.session = nil
	g.cancel = nil

	observer.feedState(false)
}

// Check before and after each observation, including the observation used for a final conditional stop.
func (g *replayGuard) check(ctx context.Context, observer *activityObserver) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.session == nil {
		return errors.New("engine event replay epoch unavailable")
	}

	changed, err := g.session.advance(ctx)
	if err != nil {
		g.cancel()
		g.session = nil
		g.cancel = nil

		observer.feedState(false)

		return err
	}

	if changed {
		// A retrospective mutation must not reopen a live feed which has just disconnected.
		observer.mu.Lock()
		observer.sequence++
		observer.mu.Unlock()
	}

	return nil
}

func (g *replayGuard) beginObservation(ctx context.Context, observer *activityObserver) guestapi.GuestActivity {
	err := g.check(ctx, observer)

	observation := observer.snapshot()
	if err != nil {
		observation.Reason = eventFeedUnavailable
	}

	return observation
}

func (g *replayGuard) finishObservation(ctx context.Context, observer *activityObserver, observation guestapi.GuestActivity) guestapi.GuestActivity {
	if err := g.check(ctx, observer); err != nil {
		observation.Reason = eventFeedUnavailable
	}

	return observer.finishInventory(observation)
}
