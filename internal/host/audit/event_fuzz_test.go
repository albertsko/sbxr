package audit

import (
	"testing"
	"time"
)

func FuzzParseEventLine(f *testing.F) {
	valid, err := marshalEvent(Event{
		ID:      1,
		Time:    time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC),
		Host:    testHost,
		Kind:    "flow",
		Verdict: verdictDeny,
		Count:   1,
	})
	if err != nil {
		f.Fatal(err)
	}

	f.Add(valid[:len(valid)-1])
	f.Add([]byte(`{}`))
	f.Add([]byte{0xff})

	f.Fuzz(func(t *testing.T, line []byte) {
		event, err := parseEventLine(line)
		if err != nil {
			return
		}

		encoded, err := marshalEvent(event)
		if err != nil {
			t.Fatalf("marshal accepted event: %v", err)
		}

		if _, err := parseEventLine(encoded[:len(encoded)-1]); err != nil {
			t.Fatalf("parse marshaled event: %v", err)
		}
	})
}
