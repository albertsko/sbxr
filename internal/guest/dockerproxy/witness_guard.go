package dockerproxy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// One observer owns one guard. The watcher installs a session only after starting its live HTTP stream.
type replayGuard struct {
	access  chan struct{}
	session *replaySession
	cancel  context.CancelFunc
}

func newReplayGuard() *replayGuard {
	return &replayGuard{access: make(chan struct{}, 1), session: nil, cancel: nil}
}

func (g *replayGuard) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("wait for event replay: %w", err)
	}

	select {
	case <-ctx.Done():
		return fmt.Errorf("wait for event replay: %w", ctx.Err())
	case g.access <- struct{}{}:
		return nil
	}
}

func (g *replayGuard) unlock() { <-g.access }

func (g *replayGuard) activate(
	ctx context.Context,
	session *replaySession,
	cancel context.CancelFunc,
	observer *activityObserver,
) error {
	if err := g.lock(ctx); err != nil {
		return err
	}
	defer g.unlock()

	changes, err := session.advance(ctx)
	if err != nil {
		return err
	}

	g.session = session
	g.cancel = cancel

	observer.feedState(true) // This opens retrospective inventory checks; headers are not evidence of live delivery.
	observer.replayMutations(changes)

	return nil
}

func (g *replayGuard) deactivate(observer *activityObserver) {
	observer.replayDisconnected()

	g.access <- struct{}{}
	defer g.unlock()

	if g.session == nil {
		return
	}

	g.session = nil
	g.cancel = nil
}

// Check before and after each observation, including the observation used for a final conditional stop.
func (g *replayGuard) check(ctx context.Context, observer *activityObserver) error {
	if err := g.lock(ctx); err != nil {
		return err
	}
	defer g.unlock()

	if g.session == nil {
		return errors.New("engine event replay epoch unavailable")
	}

	changes, err := g.session.advance(ctx)
	if err != nil {
		g.cancel()
		g.session = nil
		g.cancel = nil

		observer.replayDisconnected()

		return err
	}

	observer.replayMutations(changes)

	return nil
}

// Live records prompt a read of the same cursor used by inventories, not a second mutation count.
func (g *replayGuard) liveRecord(ctx context.Context, observer *activityObserver) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	return g.check(ctx, observer)
}

func (g *replayGuard) beginObservation(ctx context.Context, observer *activityObserver) guestapi.GuestActivity {
	err := g.check(ctx, observer)

	observation := observer.snapshot()
	if err != nil {
		observation.Reason = reasonEventFeedUnavailable
	}

	return observation
}

func (g *replayGuard) finishObservation(
	ctx context.Context,
	observer *activityObserver,
	observation guestapi.GuestActivity,
) guestapi.GuestActivity {
	if err := g.check(ctx, observer); err != nil {
		observation.Reason = reasonEventFeedUnavailable
	}

	return observer.finishInventory(observation)
}
