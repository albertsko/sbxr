package audit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testHost    = "dev"
	verdictDeny = "deny"
)

func TestOpenCreatesPrivateLog(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "audit")

	log := openTestLog(t, dir, Options{})

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}

	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("audit directory mode = %04o, want 0700", got)
	}

	fileInfo, err := os.Stat(filepath.Join(dir, auditFileName))
	if err != nil {
		t.Fatal(err)
	}

	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Errorf("audit file mode = %04o, want 0600", got)
	}

	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRejectsAuditFileSymlink(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "audit")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(t.TempDir(), "foreign")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(target, filepath.Join(dir, auditFileName)); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(dir, Options{}); err == nil {
		t.Fatal("Open() succeeded for a symlink, want O_NOFOLLOW failure")
	}
}

func TestIDsSurviveRestartAndTornTail(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "audit")

	log := openTestLog(t, dir, Options{})
	if err := log.Append(allowedEvent("one")); err != nil {
		t.Fatal(err)
	}

	if err := log.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, auditFileName)

	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := file.WriteString(`{"id":2,"time":"torn`); err != nil {
		t.Fatal(err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openTestLog(t, dir, Options{})
	if err := reopened.Append(allowedEvent("two")); err != nil {
		t.Fatal(err)
	}

	events, _, err := reopened.Query(t.Context(), Filter{}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	if got := eventIDs(events); !reflect.DeepEqual(got, []uint64{1, 2}) {
		t.Errorf("event IDs = %v, want [1 2]", got)
	}
}

func TestQueryAcrossRotatedFiles(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "audit")
	log := openTestLog(t, dir, Options{MaxBytes: 220, MaxFiles: 4})

	for _, name := range []string{"one", "two", "three"} {
		if err := log.Append(allowedEvent(name + strings.Repeat("x", 80))); err != nil {
			t.Fatal(err)
		}
	}

	events, cursor, err := log.Query(t.Context(), Filter{}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	if got := eventIDs(events); !reflect.DeepEqual(got, []uint64{2, 3}) {
		t.Errorf("event IDs = %v, want [2 3]", got)
	}

	if cursor != 3 {
		t.Errorf("cursor = %d, want 3", cursor)
	}

	if _, err := os.Stat(filepath.Join(dir, auditFileName+".1")); err != nil {
		t.Errorf("first rotated file: %v", err)
	}
}

func TestIdenticalDenialsCoalesceWithinOneSecond(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	var clockMu sync.Mutex

	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()

		return now
	}

	log := openTestLog(t, filepath.Join(t.TempDir(), "audit"), Options{Clock: clock})
	denied := deniedEvent("example.com")

	if err := log.Append(denied); err != nil {
		t.Fatal(err)
	}

	clockMu.Lock()
	now = now.Add(500 * time.Millisecond)
	clockMu.Unlock()

	if err := log.Append(denied); err != nil {
		t.Fatal(err)
	}

	events, _, err := log.Query(t.Context(), Filter{Verdict: verdictDeny}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 1 || events[0].Count != 2 {
		t.Fatalf("events = %#v, want one event with count 2", events)
	}

	if last, ok := log.LastDenied(testHost); !ok || last.Count != 2 {
		t.Errorf("LastDenied() = %#v, %v, want count 2", last, ok)
	}
}

func TestWriteFailureProducesGapBeforeNextRecord(t *testing.T) {
	t.Parallel()

	log := openTestLog(t, filepath.Join(t.TempDir(), "audit"), Options{})

	log.mu.Lock()
	if err := log.file.Close(); err != nil {
		log.mu.Unlock()
		t.Fatal(err)
	}
	log.mu.Unlock()

	if err := log.Append(allowedEvent("dropped")); err == nil {
		t.Fatal("Append() succeeded with a closed file, want write error")
	}

	if err := log.Append(allowedEvent("kept")); err != nil {
		t.Fatal(err)
	}

	events, _, err := log.Query(t.Context(), Filter{}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 2 {
		t.Fatalf("events = %#v, want gap and kept record", events)
	}

	if !events[0].Gap || events[0].ID != 1 || events[0].Count != 1 {
		t.Errorf("gap = %#v, want ID 1 and count 1", events[0])
	}

	if events[1].Gap || events[1].ID != 2 || events[1].Name != "kept" {
		t.Errorf("kept event = %#v, want ID 2", events[1])
	}
}

func TestSlowFollowerGetsGapAndNeverBlocksAppend(t *testing.T) {
	t.Parallel()

	log := openTestLog(t, filepath.Join(t.TempDir(), "audit"), Options{MaxBytes: 1 << 20})
	for index := range followerBufferSize + 16 {
		if err := log.Append(allowedEvent(string(rune('a' + index%26)))); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	events, err := log.Follow(ctx, Filter{}, 0)
	if err != nil {
		t.Fatal(err)
	}

	var received []Event
	for len(received) < followerBufferSize+1 {
		select {
		case event := <-events:
			received = append(received, event)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out after %d followed events", len(received))
		}
	}

	gap := received[len(received)-1]
	if !gap.Gap || gap.Count != 16 || gap.ID != 80 {
		t.Errorf("gap = %#v, want count 16 and ID 80", gap)
	}

	appendDone := make(chan error, 1)

	go func() {
		for range followerBufferSize * 4 {
			if err := log.Append(allowedEvent("new")); err != nil {
				appendDone <- err
				return
			}
		}

		appendDone <- nil
	}()

	select {
	case err := <-appendDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Append() blocked behind a slow follower")
	}
}

func TestSanitizesAndBoundsGuestInfluencedText(t *testing.T) {
	t.Parallel()

	log := openTestLog(t, filepath.Join(t.TempDir(), "audit"), Options{})
	event := allowedEvent(strings.Repeat("é", 200) + "\nsecret")
	event.Host = "de\x00v"

	if err := log.Append(event); err != nil {
		t.Fatal(err)
	}

	events, _, err := log.Query(t.Context(), Filter{}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	if got := events[0].Host; got != "dev" {
		t.Errorf("sanitized host = %q, want dev", got)
	}

	if strings.ContainsAny(events[0].Name, "\x00\n\r") {
		t.Errorf("sanitized name still has controls: %q", events[0].Name)
	}

	if len(events[0].Name) > maxNameBytes {
		t.Errorf("sanitized name is %d bytes, want at most %d", len(events[0].Name), maxNameBytes)
	}
}

func TestLastDeniedSurvivesRestart(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "audit")

	log := openTestLog(t, dir, Options{})
	if err := log.Append(deniedEvent("blocked.example")); err != nil {
		t.Fatal(err)
	}

	if err := log.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openTestLog(t, dir, Options{})
	event, ok := reopened.LastDenied(testHost)

	if !ok || event.Name != "blocked.example" {
		t.Errorf("LastDenied() = %#v, %v, want blocked.example", event, ok)
	}
}

func TestEventCannotRepresentRequestSecrets(t *testing.T) {
	t.Parallel()

	eventType := reflect.TypeFor[Event]()

	for _, forbidden := range []string{"Header", "Headers", "URL", "Body", "RequestLine", "Secret"} {
		if _, ok := eventType.FieldByName(forbidden); ok {
			t.Errorf("Event unexpectedly exposes %s", forbidden)
		}
	}
}

func openTestLog(t *testing.T, dir string, options Options) *Log {
	t.Helper()

	log, err := Open(dir, options)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := log.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("Close() error = %v", err)
		}
	})

	return log
}

func allowedEvent(name string) Event {
	return Event{
		Host:       testHost,
		Kind:       "flow",
		Proto:      "tcp",
		Dst:        "203.0.113.10:443",
		Name:       name,
		NameSource: "sni",
		Verdict:    "allow",
		Reason:     "allow_rule",
		Rule:       "example.com",
		Generation: 1,
	}
}

func deniedEvent(name string) Event {
	event := allowedEvent(name)
	event.Verdict = verdictDeny
	event.Reason = "default_deny"
	event.Rule = ""

	return event
}

func eventIDs(events []Event) []uint64 {
	ids := make([]uint64, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}

	return ids
}
