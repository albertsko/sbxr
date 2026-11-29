// Package audit stores and streams private egress and lifecycle audit events.
package audit

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxNameBytes  = 253
	maxFieldBytes = 512
	maxLineBytes  = 16 << 10
)

var errInvalidEvent = errors.New("invalid audit event")

// Event is one egress decision, lifecycle transition, or explicit record gap.
//
// Event deliberately has no fields for headers, URLs, request lines, bodies,
// or secret values.
type Event struct {
	ID         uint64    `json:"id"`
	Time       time.Time `json:"time"`
	Host       string    `json:"host,omitempty"`
	Kind       string    `json:"kind,omitempty"`
	Proto      string    `json:"proto,omitempty"`
	Dst        string    `json:"dst,omitempty"`
	Name       string    `json:"name,omitempty"`
	NameSource string    `json:"name_source,omitempty"`
	Verdict    string    `json:"verdict,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Rule       string    `json:"rule,omitempty"`
	Generation uint64    `json:"generation,omitzero"`
	Count      uint32    `json:"count"`
	Gap        bool      `json:"gap,omitzero"`
	Error      string    `json:"error,omitempty"`
	//exhaustruct:optional
	Attempt uint64 `json:"attempt,omitzero"`
	//exhaustruct:optional
	RuntimeEpoch uint64 `json:"runtime_epoch,omitzero"`
	//exhaustruct:optional
	Outcome LifecycleOutcome `json:"outcome,omitempty"`
	//exhaustruct:optional
	DurationMS uint64 `json:"duration_ms,omitzero"`
}

// Filter selects audit events. Empty fields match every value.
type Filter struct {
	Host    string
	Kind    string
	Proto   string
	Verdict string
	Reason  string
}

func (f Filter) match(event Event) bool {
	return (f.Host == "" || event.Host == f.Host) &&
		(f.Kind == "" || event.Kind == f.Kind) &&
		(f.Proto == "" || event.Proto == f.Proto) &&
		(f.Verdict == "" || event.Verdict == f.Verdict) &&
		(f.Reason == "" || event.Reason == f.Reason)
}

func sanitizeEvent(event Event) Event {
	event.Time = event.Time.UTC()
	event.Host = sanitizeText(event.Host, maxNameBytes)
	event.Kind = sanitizeText(event.Kind, maxNameBytes)
	event.Proto = sanitizeText(event.Proto, maxNameBytes)
	event.Dst = sanitizeText(event.Dst, maxFieldBytes)
	event.Name = sanitizeText(event.Name, maxNameBytes)
	event.NameSource = sanitizeText(event.NameSource, maxNameBytes)
	event.Verdict = sanitizeText(event.Verdict, maxNameBytes)
	event.Reason = sanitizeText(event.Reason, maxNameBytes)
	event.Rule = sanitizeText(event.Rule, maxFieldBytes)
	event.Error = sanitizeText(event.Error, maxFieldBytes)

	if event.Count == 0 {
		event.Count = 1
	}

	return event
}

func sanitizeFilter(filter Filter) Filter {
	filter.Host = sanitizeText(filter.Host, maxNameBytes)
	filter.Kind = sanitizeText(filter.Kind, maxNameBytes)
	filter.Proto = sanitizeText(filter.Proto, maxNameBytes)
	filter.Verdict = sanitizeText(filter.Verdict, maxNameBytes)
	filter.Reason = sanitizeText(filter.Reason, maxNameBytes)

	return filter
}

func sanitizeText(value string, limit int) string {
	if value == "" || limit <= 0 {
		return ""
	}

	var builder strings.Builder
	builder.Grow(min(len(value), limit))

	for _, char := range value {
		if unicode.IsControl(char) {
			continue
		}

		size := utf8.RuneLen(char)
		if size < 0 || builder.Len()+size > limit {
			break
		}

		builder.WriteRune(char)
	}

	return builder.String()
}

func marshalEvent(event Event) ([]byte, error) {
	payload, err := json.Marshal(event)
	if err != nil {
		return nil, fmt.Errorf("marshal audit event: %w", err)
	}

	if len(payload) > maxLineBytes {
		return nil, fmt.Errorf("%w: encoded line is %d bytes", errInvalidEvent, len(payload))
	}

	return append(payload, '\n'), nil
}

func parseEventLine(line []byte) (Event, error) {
	if len(line) == 0 || len(line) > maxLineBytes {
		return Event{}, fmt.Errorf("%w: line length %d", errInvalidEvent, len(line))
	}

	var event Event
	if err := json.Unmarshal(line, &event); err != nil {
		return Event{}, fmt.Errorf("%w: decode JSON: %w", errInvalidEvent, err)
	}

	if event.ID == 0 {
		return Event{}, fmt.Errorf("%w: ID is zero", errInvalidEvent)
	}

	if event.Time.IsZero() {
		return Event{}, fmt.Errorf("%w: time is zero", errInvalidEvent)
	}

	if event.Count == 0 {
		return Event{}, fmt.Errorf("%w: count is zero", errInvalidEvent)
	}

	event = sanitizeEvent(event)
	if err := event.validateLifecycle(); err != nil {
		return Event{}, err
	}

	return event, nil
}

type denialKey struct {
	host       string
	kind       string
	proto      string
	dst        string
	name       string
	nameSource string
	verdict    string
	reason     string
	rule       string
	generation uint64
}

func eventDenialKey(event Event) denialKey {
	return denialKey{
		host:       event.Host,
		kind:       event.Kind,
		proto:      event.Proto,
		dst:        event.Dst,
		name:       event.Name,
		nameSource: event.NameSource,
		verdict:    event.Verdict,
		reason:     event.Reason,
		rule:       event.Rule,
		generation: event.Generation,
	}
}
