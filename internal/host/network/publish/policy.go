package publish

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	minPort = 1
	maxPort = 65535
)

// PortRange is an inclusive range of valid TCP or UDP ports.
type PortRange struct {
	first uint16
	last  uint16
}

// NewPortRange returns an inclusive port range.
func NewPortRange(first, last uint16) (PortRange, error) {
	if first < minPort {
		return PortRange{}, fmt.Errorf("port range start %d is outside %d-%d", first, minPort, maxPort)
	}

	if last < first {
		return PortRange{}, fmt.Errorf("port range %d-%d ends before it starts", first, last)
	}

	return PortRange{first: first, last: last}, nil
}

// ParsePortRange parses one port or an inclusive first-last range.
func ParsePortRange(text string) (PortRange, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return PortRange{}, fmt.Errorf("port range is empty")
	}

	firstText, lastText, hasDash := strings.Cut(text, "-")
	if hasDash && strings.Contains(lastText, "-") {
		return PortRange{}, fmt.Errorf("port range %q has more than one dash", text)
	}

	if !hasDash {
		lastText = firstText
	}

	first, err := parsePort(firstText)
	if err != nil {
		return PortRange{}, fmt.Errorf("parse port range %q start: %w", text, err)
	}

	last, err := parsePort(lastText)
	if err != nil {
		return PortRange{}, fmt.Errorf("parse port range %q end: %w", text, err)
	}

	return NewPortRange(first, last)
}

func parsePort(text string) (uint16, error) {
	if text == "" || strings.TrimSpace(text) != text {
		return 0, fmt.Errorf("port %q is not an unsigned decimal integer", text)
	}

	value, err := strconv.ParseUint(text, 10, 16)
	if err != nil || value < minPort {
		return 0, fmt.Errorf("port %q is outside %d-%d", text, minPort, maxPort)
	}

	return uint16(value), nil
}

// First returns the first port in the range.
func (r PortRange) First() uint16 {
	return r.first
}

// Last returns the last port in the range.
func (r PortRange) Last() uint16 {
	return r.last
}

// Contains reports whether port is in the range.
func (r PortRange) Contains(port uint16) bool {
	return r.first != 0 && port >= r.first && port <= r.last
}

// String returns the normalized range.
func (r PortRange) String() string {
	if r.first == r.last {
		return strconv.Itoa(int(r.first))
	}

	return strconv.Itoa(int(r.first)) + "-" + strconv.Itoa(int(r.last))
}

// Policy is an immutable port admission policy.
type Policy struct {
	allow []PortRange
	deny  []PortRange
}

// NewPolicy returns a policy. A nil allow list selects the default 1024-65535 range.
func NewPolicy(allow, deny []PortRange) Policy {
	if allow == nil {
		allow = []PortRange{{first: 1024, last: maxPort}}
	}

	return Policy{
		allow: slices.Clone(allow),
		deny:  slices.Clone(deny),
	}
}

// Allows reports whether a requested port passes deny-then-allow evaluation.
func (p Policy) Allows(port uint16) bool {
	if port == 0 || rangesContain(p.deny, port) {
		return false
	}

	return rangesContain(p.allow, port)
}

func rangesContain(ranges []PortRange, port uint16) bool {
	for _, portRange := range ranges {
		if portRange.Contains(port) {
			return true
		}
	}

	return false
}
