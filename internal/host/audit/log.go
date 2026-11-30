package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/logging"
)

const (
	defaultMaxBytes      = 16 << 20
	defaultMaxFiles      = 4
	defaultQueryLimit    = 100
	followerBufferSize   = 64
	denialCoalesceWindow = 1 * time.Second
)

// ErrClosed means the audit log has been closed.
var ErrClosed = errors.New("audit log is closed")

// Options configures a private rotating audit log.
type Options struct {
	MaxBytes int64
	MaxFiles int
	Clock    func() time.Time
	Logger   *slog.Logger
}

// Log is a private rotating NDJSON audit log.
type Log struct {
	mu sync.Mutex

	dir      string
	path     string
	options  Options
	file     *os.File
	fileSize int64
	nextID   uint64
	closed   bool

	pending       *Event
	pendingKey    denialKey
	pendingLast   time.Time
	pendingTimer  *time.Timer
	pendingGap    *Event
	lastDenied    map[string]Event
	followers     map[*follower]struct{}
	followerGroup sync.WaitGroup
	done          chan struct{}
}

// Open opens or creates the audit log in dir.
func Open(dir string, options Options) (*Log, error) {
	if options.MaxBytes == 0 {
		options.MaxBytes = defaultMaxBytes
	}

	if options.MaxFiles == 0 {
		options.MaxFiles = defaultMaxFiles
	}

	if options.MaxBytes < 1 {
		return nil, fmt.Errorf("audit max bytes must be positive")
	}

	if options.MaxFiles < 1 {
		return nil, fmt.Errorf("audit max files must be positive")
	}

	if options.Clock == nil {
		options.Clock = time.Now
	}

	if options.Logger == nil {
		options.Logger = slog.New(slog.DiscardHandler)
	}

	if err := ensurePrivateDir(dir); err != nil {
		return nil, err
	}

	log := &Log{
		mu:            sync.Mutex{},
		dir:           dir,
		path:          auditPath(dir),
		options:       options,
		file:          nil,
		fileSize:      0,
		nextID:        0,
		closed:        false,
		pending:       nil,
		pendingKey:    denialKey{},
		pendingLast:   time.Time{},
		pendingTimer:  nil,
		pendingGap:    nil,
		lastDenied:    make(map[string]Event),
		followers:     make(map[*follower]struct{}),
		followerGroup: sync.WaitGroup{},
		done:          make(chan struct{}),
	}

	if err := log.openCurrentLocked(); err != nil {
		return nil, err
	}

	if err := log.loadStateLocked(); err != nil {
		_ = log.file.Close()
		return nil, err
	}

	if err := log.pruneOldFilesLocked(); err != nil {
		_ = log.file.Close()
		return nil, err
	}

	return log, nil
}

// Append assigns an ID and time to e and appends it to the audit log.
func (log *Log) Append(event Event) error {
	log.mu.Lock()
	defer log.mu.Unlock()

	if log.closed {
		return ErrClosed
	}

	now := log.options.Clock().UTC()
	event.ID = 0
	event.Time = now
	event.Gap = false
	event.Error = ""

	event = sanitizeEvent(event)
	if err := event.validateLifecycle(); err != nil {
		return err
	}

	if event.Verdict == "deny" {
		key := eventDenialKey(event)
		if log.pending != nil &&
			log.pendingKey == key &&
			!now.Before(log.pendingLast) &&
			now.Sub(log.pendingLast) <= denialCoalesceWindow {
			if log.pending.Count < math.MaxUint32 {
				log.pending.Count++
			}

			log.pendingLast = now
			log.lastDenied[event.Host] = *log.pending
			log.resetPendingTimerLocked()

			return nil
		}

		flushErr := log.flushPendingLocked()
		log.assignIDLocked(&event)
		log.pending = &event
		log.pendingKey = key
		log.pendingLast = now
		log.lastDenied[event.Host] = event
		log.resetPendingTimerLocked()

		return flushErr
	}

	flushErr := log.flushPendingLocked()
	log.assignIDLocked(&event)
	writeErr := log.writeEventLocked(event)

	return errors.Join(flushErr, writeErr)
}

// Query returns matching records after the cursor and the next cursor.
func (log *Log) Query(
	ctx context.Context,
	filter Filter,
	after uint64,
	limit int,
) ([]Event, uint64, error) {
	if err := ctx.Err(); err != nil {
		return nil, after, fmt.Errorf("query audit log: %w", err)
	}

	if limit <= 0 {
		limit = defaultQueryLimit
	}

	log.mu.Lock()
	defer log.mu.Unlock()

	if log.closed {
		return nil, after, ErrClosed
	}

	if err := log.flushPendingLocked(); err != nil {
		return nil, after, err
	}

	return log.queryLocked(ctx, sanitizeFilter(filter), after, limit)
}

// Follow returns matching records after the cursor and then follows new records.
//
// The returned channel has a bounded buffer. A slow follower receives a gap
// record instead of blocking appenders.
func (log *Log) Follow(
	ctx context.Context,
	filter Filter,
	after uint64,
) (<-chan Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("follow audit log: %w", err)
	}

	log.mu.Lock()
	defer log.mu.Unlock()

	if log.closed {
		return nil, ErrClosed
	}

	if err := log.flushPendingLocked(); err != nil {
		return nil, err
	}

	events, _, err := log.queryLocked(ctx, sanitizeFilter(filter), after, math.MaxInt)
	if err != nil {
		return nil, err
	}

	follower := newFollower(ctx, log, sanitizeFilter(filter), events)
	log.followers[follower] = struct{}{}
	log.followerGroup.Go(follower.run)

	return follower.output, nil
}

// LastDenied returns the newest denied event for host.
func (log *Log) LastDenied(host string) (Event, bool) {
	log.mu.Lock()
	defer log.mu.Unlock()

	event, ok := log.lastDenied[sanitizeText(host, maxNameBytes)]

	return event, ok
}

// Close flushes pending records, closes the file, and stops followers.
func (log *Log) Close() error {
	log.mu.Lock()
	if log.closed {
		log.mu.Unlock()
		return nil
	}

	log.closed = true
	if log.pendingTimer != nil {
		log.pendingTimer.Stop()
		log.pendingTimer = nil
	}

	flushErr := log.flushPendingLocked()
	close(log.done)

	var fileErr error
	if log.file != nil {
		fileErr = errors.Join(log.file.Sync(), log.file.Close())
		log.file = nil
	}

	log.mu.Unlock()
	log.followerGroup.Wait()

	return errors.Join(flushErr, fileErr)
}

func (log *Log) assignIDLocked(event *Event) {
	if log.nextID < math.MaxUint64 {
		log.nextID++
	}

	event.ID = log.nextID
}

func (log *Log) resetPendingTimerLocked() {
	if log.pendingTimer == nil {
		log.pendingTimer = time.AfterFunc(denialCoalesceWindow, log.flushPendingOnTimer)
		return
	}

	log.pendingTimer.Reset(denialCoalesceWindow)
}

func (log *Log) flushPendingOnTimer() {
	log.mu.Lock()
	defer log.mu.Unlock()

	if log.closed || log.pending == nil {
		return
	}

	if err := log.flushPendingLocked(); err != nil {
		log.options.Logger.Error("audit denial flush failed", logging.Err(err))
	}
}

func (log *Log) flushPendingLocked() error {
	if log.pending == nil {
		return nil
	}

	if log.pendingTimer != nil {
		log.pendingTimer.Stop()
		log.pendingTimer = nil
	}

	event := *log.pending
	log.pending = nil
	log.pendingKey = denialKey{}
	log.pendingLast = time.Time{}

	return log.writeEventLocked(event)
}

func (log *Log) writeEventLocked(event Event) error {
	if log.pendingGap != nil && !event.Gap {
		gap := *log.pendingGap
		gap.Time = log.options.Clock().UTC()

		if err := log.writeRecordLocked(gap); err != nil {
			log.noteDroppedLocked(event.ID, err)
			return err
		}

		log.pendingGap = nil
		log.broadcastLocked(gap)
	}

	if err := log.writeRecordLocked(event); err != nil {
		log.noteDroppedLocked(event.ID, err)
		return err
	}

	log.broadcastLocked(event)

	return nil
}

func (log *Log) noteDroppedLocked(id uint64, err error) {
	if log.pendingGap == nil {
		log.pendingGap = &Event{
			ID:         id,
			Time:       log.options.Clock().UTC(),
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
			Count:      1,
			Gap:        true,
			Error:      sanitizeText(err.Error(), maxFieldBytes),
		}
	} else {
		log.pendingGap.ID = max(log.pendingGap.ID, id)
		if log.pendingGap.Count < math.MaxUint32 {
			log.pendingGap.Count++
		}
	}

	if log.file != nil {
		_ = log.file.Close()
		log.file = nil
	}

	log.fileSize = 0
}

func (log *Log) broadcastLocked(event Event) {
	for follower := range log.followers {
		if follower.filter.match(event) || event.Gap {
			follower.enqueue(event)
		}
	}
}

func (log *Log) removeFollower(follower *follower) {
	log.mu.Lock()
	defer log.mu.Unlock()

	delete(log.followers, follower)
}
