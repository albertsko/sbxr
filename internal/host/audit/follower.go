package audit

import (
	"context"
	"math"
	"sync"
)

type follower struct {
	log    *Log
	ctx    context.Context
	filter Filter
	output chan Event
	wake   chan struct{}

	mu            sync.Mutex
	queue         []Event
	dropping      bool
	dropped       uint32
	lastDroppedID uint64
}

func newFollower(ctx context.Context, log *Log, filter Filter, initial []Event) *follower {
	follower := &follower{
		log:           log,
		ctx:           ctx,
		filter:        filter,
		output:        make(chan Event, followerBufferSize),
		wake:          make(chan struct{}, 1),
		mu:            sync.Mutex{},
		queue:         make([]Event, 0, followerBufferSize),
		dropping:      false,
		dropped:       0,
		lastDroppedID: 0,
	}

	for _, event := range initial {
		follower.enqueue(event)
	}

	return follower
}

func (follower *follower) enqueue(event Event) {
	follower.mu.Lock()
	if follower.dropping || len(follower.queue) == cap(follower.queue) {
		follower.dropping = true
		if follower.dropped < math.MaxUint32 {
			follower.dropped++
		}

		follower.lastDroppedID = max(follower.lastDroppedID, event.ID)
	} else {
		follower.queue = append(follower.queue, event)
	}
	follower.mu.Unlock()

	select {
	case follower.wake <- struct{}{}:
	default:
	}
}

func (follower *follower) run() {
	defer close(follower.output)
	defer follower.log.removeFollower(follower)

	for {
		event, ok := follower.next()
		if !ok {
			select {
			case <-follower.ctx.Done():
				return
			case <-follower.log.done:
				return
			case <-follower.wake:
				continue
			}
		}

		select {
		case follower.output <- event:
		case <-follower.ctx.Done():
			return
		case <-follower.log.done:
			return
		}
	}
}

func (follower *follower) next() (Event, bool) {
	follower.mu.Lock()
	defer follower.mu.Unlock()

	if len(follower.queue) > 0 {
		event := follower.queue[0]
		copy(follower.queue, follower.queue[1:])
		follower.queue = follower.queue[:len(follower.queue)-1]

		return event, true
	}

	if !follower.dropping {
		return Event{}, false
	}

	gap := Event{
		ID:         follower.lastDroppedID,
		Time:       follower.log.options.Clock().UTC(),
		Host:       "",
		Kind:       "",
		Proto:      "",
		Dst:        "",
		Name:       "",
		NameSource: "",
		Verdict:    "",
		Reason:     "",
		Rule:       "",
		Generation: 0,
		Count:      follower.dropped,
		Gap:        true,
		Error:      "follower buffer overflow",
	}
	follower.dropping = false
	follower.dropped = 0
	follower.lastDroppedID = 0

	return gap, true
}
