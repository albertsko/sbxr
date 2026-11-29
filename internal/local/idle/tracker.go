package idle

import (
	"errors"
	"math"
	"sync"
	"sync/atomic"
)

var (
	// ErrAdmissionClosed means the runtime is not accepting new work.
	ErrAdmissionClosed = errors.New("idle admission is closed")
	// ErrCounterOverflow means activity can no longer be represented safely.
	ErrCounterOverflow = errors.New("idle activity counter overflow")
	// ErrInvalidKind means an activity kind is outside the fixed set.
	ErrInvalidKind = errors.New("invalid idle activity kind")
	// ErrInvalidRuntime means a runtime epoch is zero or is not newer.
	ErrInvalidRuntime = errors.New("invalid idle runtime epoch")
)

// Tracker owns host activity counts and the stop-admission linearization point.
//
// Tracker methods never perform I/O. A caller may hold a broader coordinator
// lock while calling them, but must release that lock before doing I/O.
type Tracker struct {
	mu sync.Mutex

	runtime   RuntimeEpoch
	sequence  MutationSequence
	counts    ActivityCounts
	accepting bool
	complete  bool
	reason    Reason
	draining  TransitionID
}

// Lease holds one activity admission until Release retires it.
//
// A Lease must not be copied after first use.
type Lease struct {
	tracker  *Tracker
	runtime  RuntimeEpoch
	kind     Kind
	released atomic.Bool
}

// NewTracker returns an inactive host activity tracker.
func NewTracker() *Tracker {
	return &Tracker{
		mu:        sync.Mutex{},
		runtime:   0,
		sequence:  0,
		counts:    ActivityCounts{},
		accepting: false,
		complete:  false,
		reason:    ReasonNotReady,
		draining:  0,
	}
}

// Open begins admission for a newer runtime and invalidates older leases.
func (tracker *Tracker) Open(runtime RuntimeEpoch) error {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if runtime == 0 || runtime <= tracker.runtime {
		return ErrInvalidRuntime
	}

	tracker.runtime = runtime
	tracker.sequence = 0
	tracker.counts = ActivityCounts{}
	tracker.accepting = true
	tracker.complete = false
	tracker.reason = ReasonHostIncomplete
	tracker.draining = 0

	return nil
}

// SetComplete records whether every required host activity hook is installed.
func (tracker *Tracker) SetComplete(runtime RuntimeEpoch, complete bool, reason Reason) bool {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if runtime == 0 || runtime != tracker.runtime {
		return false
	}

	if complete {
		tracker.complete = true
		tracker.reason = ReasonNone

		return true
	}

	if reason == ReasonNone || !reason.IsAReason() {
		reason = ReasonHostIncomplete
	}

	tracker.complete = false
	tracker.reason = reason

	return true
}

// Acquire admits kind before asynchronous dispatch.
func (tracker *Tracker) Acquire(kind Kind) (*Lease, error) {
	if !kind.IsAKind() {
		return nil, ErrInvalidKind
	}

	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if !tracker.accepting {
		return nil, ErrAdmissionClosed
	}

	if tracker.sequence == MutationSequence(math.MaxUint64) {
		tracker.markOverflow()

		return nil, ErrCounterOverflow
	}

	count := activityCountPointer(&tracker.counts, kind)
	if *count == math.MaxUint32 {
		tracker.markOverflow()

		return nil, ErrCounterOverflow
	}

	*count++
	tracker.sequence++

	return &Lease{
		tracker:  tracker,
		runtime:  tracker.runtime,
		kind:     kind,
		released: atomic.Bool{},
	}, nil
}

// Release retires the lease once.
//
// Release reports whether it changed the current runtime's count. Repeated
// calls and releases from an older runtime are harmless and report false.
func (lease *Lease) Release() bool {
	if lease == nil || !lease.released.CompareAndSwap(false, true) {
		return false
	}

	return lease.tracker.release(lease.runtime, lease.kind)
}

// Snapshot returns one coherent value copy.
func (tracker *Tracker) Snapshot() AdmissionSnapshot {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	return tracker.snapshot()
}

// TryCommitStop binds closed admission to transition only if expected still
// matches a complete, accepting, and empty current snapshot.
func (tracker *Tracker) TryCommitStop(expected AdmissionSnapshot, transition TransitionID) bool {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	current := tracker.snapshot()
	if transition == 0 ||
		current != expected ||
		!current.Accepting ||
		!current.Complete ||
		!current.Counts.Empty() {
		return false
	}

	tracker.accepting = false
	tracker.draining = transition

	return true
}

// SealStop makes a durably committed stop impossible to reopen.
func (tracker *Tracker) SealStop(runtime RuntimeEpoch, transition TransitionID) bool {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if runtime == 0 ||
		runtime != tracker.runtime ||
		transition == 0 ||
		transition != tracker.draining ||
		tracker.accepting {
		return false
	}

	tracker.draining = 0

	return true
}

// Reopen resumes admission after an uncommitted stop is abandoned.
func (tracker *Tracker) Reopen(runtime RuntimeEpoch, transition TransitionID) bool {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if runtime == 0 ||
		runtime != tracker.runtime ||
		transition == 0 ||
		transition != tracker.draining {
		return false
	}

	tracker.accepting = true
	tracker.draining = 0

	return true
}

// Close prevents new admission without discarding current counts.
func (tracker *Tracker) Close(runtime RuntimeEpoch) bool {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if runtime == 0 || runtime != tracker.runtime {
		return false
	}

	tracker.accepting = false
	tracker.draining = 0

	return true
}

func (tracker *Tracker) release(runtime RuntimeEpoch, kind Kind) bool {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if runtime != tracker.runtime {
		return false
	}

	count := activityCountPointer(&tracker.counts, kind)
	if count == nil || *count == 0 {
		tracker.complete = false
		tracker.reason = ReasonHostIncomplete

		return false
	}

	*count--

	if tracker.sequence == MutationSequence(math.MaxUint64) {
		tracker.markOverflow()

		return true
	}

	tracker.sequence++

	return true
}

func (tracker *Tracker) snapshot() AdmissionSnapshot {
	return AdmissionSnapshot{
		RuntimeEpoch: tracker.runtime,
		Sequence:     tracker.sequence,
		Counts:       tracker.counts,
		Accepting:    tracker.accepting,
		Complete:     tracker.complete,
		Reason:       tracker.reason,
	}
}

func (tracker *Tracker) markOverflow() {
	tracker.complete = false
	tracker.reason = ReasonCounterOverflow
}
