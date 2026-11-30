package dockerproxy

import (
	"bufio"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
)

// Moby docker-v29.10.1 daemon/events/events.go: eventsLimit bounds the global, unfiltered ring.
const (
	replayCapacity     = 256
	replayMaxBytes     = 8 << 20
	containerEventType = "container"
)

type replayRecord struct {
	hash   [sha256.Size]byte
	work   bool
	create string
}

func readReplayRing(reader io.Reader) ([]replayRecord, error) {
	limited := &io.LimitedReader{R: reader, N: replayMaxBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), maxEventSize)

	var records []replayRecord
	for scanner.Scan() {
		if len(records) == replayCapacity {
			return nil, errors.New("event replay exceeded pinned ring capacity")
		}

		var event dockerEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return nil, fmt.Errorf("decode replay record: %w", err)
		}

		if event.Type == "" || event.Action == "" || event.TimeNano <= 0 {
			return nil, errors.New("unclassified event replay record")
		}

		record := replayRecord{hash: sha256.Sum256(scanner.Bytes()), work: event.Type == containerEventType, create: ""}
		if record.work && event.Scope == "local" && event.Action == "create" && validEngineID(event.Actor.ID) {
			// Moby logs create once after it creates this unique container ID (daemon/create.go).
			record.create = event.Actor.ID
		}

		records = append(records, record)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read complete Docker event replay: %w", err)
	}

	if limited.N == 0 {
		return nil, errors.New("engine event replay exceeded byte limit")
	}

	return records, nil
}

// replayDelta compares append order on one engine process, not timestamps or listener counts.
func replayDelta(before, after []replayRecord) ([]replayRecord, bool) {
	if len(after) < replayCapacity {
		if len(before) > len(after) || !slices.Equal(before, after[:len(before)]) {
			return nil, false
		}

		return after[len(before):], true
	}

	// A full ring can wrap arbitrarily many times between reads.
	// Use a retained one-shot container creation as an ordering anchor, not an equal wall timestamp.
	for index, record := range slices.Backward(before) {
		if record.create == "" {
			continue
		}

		start := slices.Index(after, record)
		if start < 0 {
			return nil, false
		}

		end := start + len(before[index:])
		if end > len(after) || !slices.Equal(before[index:], after[start:end]) {
			return nil, false
		}

		return after[end:], true
	}

	return nil, false
}
