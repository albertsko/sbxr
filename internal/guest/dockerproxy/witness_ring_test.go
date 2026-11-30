package dockerproxy

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestReplayRingOrdersMutationsByAppendNotClock(t *testing.T) {
	t.Parallel()

	reader, writer := io.Pipe()
	go func() {
		_, err := io.WriteString(writer, `{"Type":"network","Action":"create","timeNano":10}
{"Type":"container","Action":"start","timeNano":9}
{"Type":"container","Action":"die","timeNano":9}
`)
		_ = writer.CloseWithError(err)
	}()

	defer func() { _ = reader.Close() }()

	ring, err := readReplayRing(reader)
	if err != nil {
		t.Fatal(err)
	}

	work, ok := replayDelta(ring[:1], ring)
	if !ok || len(work) != 2 || !work[0].work || !work[1].work {
		t.Fatal("transient workload lost when host clock tied or went backward")
	}
}

func TestReplayRingRequiresOrderingAnchorAfterWrap(t *testing.T) {
	t.Parallel()

	var events strings.Builder
	for index := range replayCapacity + 1 {
		_, _ = fmt.Fprintf(&events, `{"Type":"network","Action":"create","timeNano":%d}`+"\n", index+1)
	}

	lines := strings.Split(strings.TrimSpace(events.String()), "\n")
	lines[1] = `{"Type":"container","Action":"create","scope":"local","Actor":{"ID":"` + strings.Repeat("a", 64) + `"},"timeNano":2}`

	before, err := readReplayRing(strings.NewReader(strings.Join(lines[:replayCapacity], "\n")))
	if err != nil {
		t.Fatal(err)
	}

	after, err := readReplayRing(strings.NewReader(strings.Join(lines[1:], "\n")))
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := replayDelta(nil, after); ok {
		t.Fatal("full ring cannot prove the gap from an empty baseline")
	}

	if _, ok := replayDelta(before[2:], after); ok {
		t.Fatal("timestamps or ordinary repeated records cannot anchor a full ring")
	}

	if added, ok := replayDelta(before, after); !ok || len(added) != 1 || added[0].work {
		t.Fatal("lost retained unique creation anchor or counted network change as container work")
	}

	if _, err := readReplayRing(strings.NewReader(events.String())); err == nil {
		t.Fatal("accepted more records than the pinned engine can return")
	}
}

func TestReplayGuardUnavailableBlocksFinalObservation(t *testing.T) {
	t.Parallel()

	observer := newObserver()
	if err := observer.beginAdmission(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	observer.event()

	var guard replayGuard

	start := guard.beginObservation(t.Context(), observer)
	if start.Reason != eventFeedUnavailable {
		t.Fatal("a live event without a replay baseline authorized the inventory")
	}

	finish := guard.finishObservation(t.Context(), observer, observer.snapshot())
	if finish.Complete || finish.Reason != eventFeedUnavailable {
		t.Fatal("lost replay baseline authorized the final fence")
	}
}
