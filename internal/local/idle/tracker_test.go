package idle_test

import (
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/albertsko/sbxr/internal/local/idle"
)

func TestTrackerAcquireRelease(t *testing.T) {
	t.Parallel()

	tracker := openCompleteTracker(t)
	before := tracker.Snapshot()

	lease, err := tracker.Acquire(idle.KindDockerConnections)
	if err != nil {
		t.Fatal(err)
	}

	active := tracker.Snapshot()
	if active.Sequence != before.Sequence+1 {
		t.Fatalf("active sequence = %d, want %d", active.Sequence, before.Sequence+1)
	}

	if active.Counts.DockerConnections != 1 {
		t.Fatalf("active Docker connections = %d, want 1", active.Counts.DockerConnections)
	}

	if !lease.Release() {
		t.Fatal("first release did not retire the lease")
	}

	if lease.Release() {
		t.Fatal("second release retired the lease")
	}

	after := tracker.Snapshot()
	if after.Sequence != before.Sequence+2 {
		t.Fatalf("released sequence = %d, want %d", after.Sequence, before.Sequence+2)
	}

	if !after.Counts.Empty() {
		t.Fatalf("released counts = %+v, want empty", after.Counts)
	}
}

func TestTrackerOldRuntimeReleaseIsHarmless(t *testing.T) {
	t.Parallel()

	tracker := openCompleteTracker(t)

	lease, err := tracker.Acquire(idle.KindHostRPC)
	if err != nil {
		t.Fatal(err)
	}

	if err := tracker.Open(2); err != nil {
		t.Fatal(err)
	}

	if !tracker.SetComplete(2, true, idle.ReasonNone) {
		t.Fatal("mark runtime 2 complete")
	}

	if lease.Release() {
		t.Fatal("old runtime release changed the new runtime")
	}

	snapshot := tracker.Snapshot()
	if snapshot.RuntimeEpoch != 2 {
		t.Fatalf("runtime = %d, want 2", snapshot.RuntimeEpoch)
	}

	if snapshot.Sequence != 0 || !snapshot.Counts.Empty() {
		t.Fatalf("snapshot after old release = %+v, want fresh runtime", snapshot)
	}
}

func TestTrackerShortActivityInvalidatesCandidate(t *testing.T) {
	t.Parallel()

	tracker := openCompleteTracker(t)
	candidate := tracker.Snapshot()

	lease, err := tracker.Acquire(idle.KindPublishedTCP)
	if err != nil {
		t.Fatal(err)
	}

	if !lease.Release() {
		t.Fatal("release short activity")
	}

	if tracker.TryCommitStop(candidate, 1) {
		t.Fatal("committed a candidate from before short activity")
	}
}

func TestTrackerCommitLinearizesWithAcquire(t *testing.T) {
	t.Parallel()

	for range 100 {
		tracker := openCompleteTracker(t)
		candidate := tracker.Snapshot()
		start := make(chan struct{})

		var (
			acquired  atomic.Bool
			committed atomic.Bool
			wg        sync.WaitGroup
		)

		wg.Go(func() {
			<-start

			lease, err := tracker.Acquire(idle.KindDockerConnections)
			if err == nil {
				acquired.Store(true)
				lease.Release()

				return
			}

			if !errors.Is(err, idle.ErrAdmissionClosed) {
				t.Errorf("acquire error = %v, want admission closed", err)
			}
		})
		wg.Go(func() {
			<-start
			committed.Store(tracker.TryCommitStop(candidate, 1))
		})

		close(start)
		wg.Wait()

		if acquired.Load() == committed.Load() {
			t.Fatalf("acquired = %t, committed = %t, want exactly one", acquired.Load(), committed.Load())
		}
	}
}

func TestTrackerConcurrentAcquireRelease(t *testing.T) {
	t.Parallel()

	const workers = 100

	var wg sync.WaitGroup

	tracker := openCompleteTracker(t)

	for range workers {
		wg.Go(func() {
			lease, err := tracker.Acquire(idle.KindEgressTCP)
			if err != nil {
				t.Error(err)

				return
			}

			if !lease.Release() {
				t.Error("release did not retire current lease")
			}
		})
	}

	wg.Wait()

	snapshot := tracker.Snapshot()
	if snapshot.Sequence != workers*2 {
		t.Fatalf("sequence = %d, want %d", snapshot.Sequence, workers*2)
	}

	if !snapshot.Counts.Empty() {
		t.Fatalf("counts = %+v, want empty", snapshot.Counts)
	}
}

func TestTrackerRejectsInvalidInputs(t *testing.T) {
	t.Parallel()

	tracker := idle.NewTracker()
	if err := tracker.Open(0); !errors.Is(err, idle.ErrInvalidRuntime) {
		t.Fatalf("Open(0) error = %v, want invalid runtime", err)
	}

	if err := tracker.Open(1); err != nil {
		t.Fatal(err)
	}

	if err := tracker.Open(1); !errors.Is(err, idle.ErrInvalidRuntime) {
		t.Fatalf("Open(same runtime) error = %v, want invalid runtime", err)
	}

	if _, err := tracker.Acquire(idle.Kind(255)); !errors.Is(err, idle.ErrInvalidKind) {
		t.Fatalf("Acquire(invalid) error = %v, want invalid kind", err)
	}

	if !tracker.Close(1) {
		t.Fatal("close current runtime")
	}

	if _, err := tracker.Acquire(idle.KindAttach); !errors.Is(err, idle.ErrAdmissionClosed) {
		t.Fatalf("Acquire(closed) error = %v, want admission closed", err)
	}
}

func TestTrackerRejectsRuntimeRegression(t *testing.T) {
	t.Parallel()

	tracker := openCompleteTracker(t)
	if err := tracker.Open(2); err != nil {
		t.Fatal(err)
	}

	if err := tracker.Open(1); !errors.Is(err, idle.ErrInvalidRuntime) {
		t.Fatalf("Open(older runtime) error = %v, want invalid runtime", err)
	}

	snapshot := tracker.Snapshot()
	if snapshot.RuntimeEpoch != 2 {
		t.Fatalf("runtime = %d, want 2", snapshot.RuntimeEpoch)
	}
}

func TestTrackerReopenIsTransitionScoped(t *testing.T) {
	t.Parallel()

	tracker := openCompleteTracker(t)

	candidate := tracker.Snapshot()
	if !tracker.TryCommitStop(candidate, 10) {
		t.Fatal("commit transition 10")
	}

	if tracker.Reopen(1, 9) {
		t.Fatal("stale transition reopened admission")
	}

	if _, err := tracker.Acquire(idle.KindDockerConnections); !errors.Is(err, idle.ErrAdmissionClosed) {
		t.Fatalf("Acquire() error = %v, want admission closed", err)
	}

	if !tracker.Reopen(1, 10) {
		t.Fatal("current transition did not reopen admission")
	}

	next := tracker.Snapshot()
	if !tracker.TryCommitStop(next, 11) {
		t.Fatal("commit transition 11")
	}

	if tracker.Reopen(1, 10) {
		t.Fatal("delayed transition 10 reopened transition 11")
	}
}

func TestTrackerSealedStopCannotReopen(t *testing.T) {
	t.Parallel()

	tracker := openCompleteTracker(t)

	candidate := tracker.Snapshot()
	if !tracker.TryCommitStop(candidate, 10) {
		t.Fatal("commit transition 10")
	}

	if tracker.SealStop(1, 9) {
		t.Fatal("stale transition sealed the stop")
	}

	if !tracker.SealStop(1, 10) {
		t.Fatal("seal transition 10")
	}

	if tracker.Reopen(1, 10) {
		t.Fatal("sealed transition reopened admission")
	}

	if _, err := tracker.Acquire(idle.KindHostRPC); !errors.Is(err, idle.ErrAdmissionClosed) {
		t.Fatalf("Acquire() error = %v, want admission closed", err)
	}
}

func TestActivityCounts(t *testing.T) {
	t.Parallel()

	counts := idle.ActivityCounts{
		DockerConnections:      1,
		GuestDockerConnections: 2,
		Containers:             3,
		Builds:                 4,
		BuildKitSessions:       5,
		Exec:                   6,
		Attach:                 7,
		PublishedTCP:           8,
		PublishedUDP:           9,
		EgressTCP:              10,
		EgressUDP:              11,
		DNSQueries:             12,
		HostShell:              13,
		HostRPC:                14,
	}

	if got := counts.Total(); got != 105 {
		t.Fatalf("Total() = %d, want 105", got)
	}

	if counts.Empty() {
		t.Fatal("nonzero counts reported empty")
	}

	if count, ok := counts.Count(idle.KindDNSQueries); !ok || count != 12 {
		t.Fatalf("Count(dns_queries) = %d, %t, want 12, true", count, ok)
	}

	if count, ok := counts.Count(idle.Kind(255)); ok || count != 0 {
		t.Fatalf("Count(invalid) = %d, %t, want 0, false", count, ok)
	}

	activity := counts.Nonzero()
	if len(activity) != len(idle.KindValues()) {
		t.Fatalf("Nonzero() length = %d, want %d", len(activity), len(idle.KindValues()))
	}

	kinds := make([]string, 0, len(activity))
	for _, item := range activity {
		kinds = append(kinds, item.Kind.String())
	}

	if !slices.IsSorted(kinds) {
		t.Fatalf("Nonzero() kinds = %v, want lexical order", kinds)
	}
}

func openCompleteTracker(t *testing.T) *idle.Tracker {
	t.Helper()

	tracker := idle.NewTracker()
	if err := tracker.Open(1); err != nil {
		t.Fatal(err)
	}

	if !tracker.SetComplete(1, true, idle.ReasonNone) {
		t.Fatal("mark tracker complete")
	}

	return tracker
}
