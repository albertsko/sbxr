package policy

import (
	"fmt"
	"net/netip"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

const (
	maxNameLength  = 253
	maxLabelLength = 63
)

type ruleKind uint8

const (
	ruleDomainExact ruleKind = iota
	ruleDomainWildcard
	ruleAddr
	rulePrefix
)

// Rule is one normalized domain, address, or prefix rule.
type Rule struct {
	kind   ruleKind
	name   string
	addr   netip.Addr
	prefix netip.Prefix
}

// NormalizeName returns the canonical DNS form of s.
func NormalizeName(s string) (string, error) {
	if s == "" {
		return "", fmt.Errorf("name is empty")
	}

	if !utf8.ValidString(s) {
		return "", fmt.Errorf("name is not valid UTF-8")
	}

	ascii, err := idna.Lookup.ToASCII(s)
	if err != nil {
		return "", fmt.Errorf("normalize name %q: %w", s, err)
	}

	ascii = strings.ToLower(ascii)

	ascii = strings.TrimSuffix(ascii, ".")
	if ascii == "" {
		return "", fmt.Errorf("name %q has no labels", s)
	}

	if len(ascii) > maxNameLength {
		return "", fmt.Errorf("name %q exceeds %d bytes", s, maxNameLength)
	}

	for label := range strings.SplitSeq(ascii, ".") {
		if err := validateLabel(label); err != nil {
			return "", fmt.Errorf("normalize name %q: %w", s, err)
		}
	}

	return ascii, nil
}

func validateLabel(label string) error {
	if label == "" {
		return fmt.Errorf("name contains an empty label")
	}

	if len(label) > maxLabelLength {
		return fmt.Errorf("label %q exceeds %d bytes", label, maxLabelLength)
	}

	if label[0] == '-' || label[len(label)-1] == '-' {
		return fmt.Errorf("label %q starts or ends with a hyphen", label)
	}

	for _, c := range []byte(label) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			continue
		}

		return fmt.Errorf("label %q contains an invalid character", label)
	}

	return nil
}

// ParseRule parses and normalizes one domain, address, or prefix rule.
func ParseRule(s string) (Rule, error) {
	text := strings.TrimSpace(s)
	if text == "" {
		return Rule{}, fmt.Errorf("rule is empty")
	}

	if prefix, err := netip.ParsePrefix(text); err == nil {
		normalized, err := normalizePrefix(prefix)
		if err != nil {
			return Rule{}, fmt.Errorf("parse rule %q: %w", s, err)
		}

		return Rule{kind: rulePrefix, name: "", addr: netip.Addr{}, prefix: normalized}, nil
	}

	if addr, err := netip.ParseAddr(text); err == nil {
		if addr.Zone() != "" {
			return Rule{}, fmt.Errorf("parse rule %q: scoped addresses are not supported", s)
		}

		return Rule{kind: ruleAddr, name: "", addr: normalizeAddr(addr), prefix: netip.Prefix{}}, nil
	}

	if name, wildcard := strings.CutPrefix(text, "*."); wildcard {
		normalized, err := NormalizeName(name)
		if err != nil {
			return Rule{}, fmt.Errorf("parse wildcard rule %q: %w", s, err)
		}

		return Rule{kind: ruleDomainWildcard, name: normalized, addr: netip.Addr{}, prefix: netip.Prefix{}}, nil
	}

	normalized, err := NormalizeName(text)
	if err != nil {
		return Rule{}, fmt.Errorf("parse domain rule %q: %w", s, err)
	}

	return Rule{kind: ruleDomainExact, name: normalized, addr: netip.Addr{}, prefix: netip.Prefix{}}, nil
}

func normalizePrefix(prefix netip.Prefix) (netip.Prefix, error) {
	addr := prefix.Addr()
	if addr.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("scoped prefixes are not supported")
	}

	if addr.Is4In6() {
		if prefix.Bits() < 96 {
			return netip.Prefix{}, fmt.Errorf("IPv4-mapped prefix length %d is shorter than 96", prefix.Bits())
		}

		return netip.PrefixFrom(addr.Unmap(), prefix.Bits()-96).Masked(), nil
	}

	return netip.PrefixFrom(addr, prefix.Bits()).Masked(), nil
}

func normalizeAddr(addr netip.Addr) netip.Addr {
	return addr.WithZone("").Unmap()
}

// String returns the canonical rule text.
func (r Rule) String() string {
	switch r.kind {
	case ruleDomainExact:
		return r.name
	case ruleDomainWildcard:
		return "*." + r.name
	case ruleAddr:
		return r.addr.String()
	case rulePrefix:
		return r.prefix.String()
	default:
		return ""
	}
}

func (r Rule) isDomain() bool {
	return r.kind == ruleDomainExact || r.kind == ruleDomainWildcard
}

func (r Rule) matchesName(name string) bool {
	switch r.kind {
	case ruleDomainExact:
		return name == r.name
	case ruleDomainWildcard:
		return len(name) > len(r.name) &&
			strings.HasSuffix(name, r.name) &&
			name[len(name)-len(r.name)-1] == '.'
	case ruleAddr, rulePrefix:
		return false
	}

	return false
}

func (r Rule) matchesAddr(addr netip.Addr) bool {
	addr = normalizeAddr(addr)

	switch r.kind {
	case ruleAddr:
		return addr == r.addr
	case rulePrefix:
		return r.prefix.Contains(addr)
	case ruleDomainExact, ruleDomainWildcard:
		return false
	}

	return false
}
