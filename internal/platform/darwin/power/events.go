// Package power observes macOS physical-host power changes.
package power

//go:generate go tool enumer -type=Event -linecomment -output=events_enumer.go

// Event identifies a physical-host power observation.
type Event uint8

const (
	EventSuspend      Event = iota // suspend
	EventResume                    // resume
	EventRefresh                   // refresh
	EventCoverageLost              // coverage_lost
)
