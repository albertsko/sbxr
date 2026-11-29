package policy

import (
	"fmt"
	"net/netip"
	"slices"
)

// Decision is the result of one policy evaluation.
type Decision struct {
	Verdict    Verdict
	Reason     Reason
	Rule       string
	Generation uint64
}

// Options configures a compiled policy.
type Options struct {
	Allow      []string
	Deny       []string
	FixedDeny  func(dst netip.AddrPort) bool
	Generation uint64
}

// Policy is an immutable compiled egress policy.
type Policy struct {
	allow      []Rule
	deny       []Rule
	fixedDeny  func(dst netip.AddrPort) bool
	generation uint64
	closed     bool
}

// Flow describes one egress flow and its verified destination names.
type Flow struct {
	Proto      Proto
	Dst        netip.AddrPort
	Names      []string
	NameSource string
}

// Compile parses opts and returns an immutable policy.
func Compile(opts Options) (*Policy, error) {
	allow, err := parseRules("allow", opts.Allow)
	if err != nil {
		return nil, err
	}

	deny, err := parseRules("deny", opts.Deny)
	if err != nil {
		return nil, err
	}

	return &Policy{
		allow:      allow,
		deny:       deny,
		fixedDeny:  opts.FixedDeny,
		generation: opts.Generation,
		closed:     false,
	}, nil
}

func parseRules(list string, texts []string) ([]Rule, error) {
	rules := make([]Rule, len(texts))
	for i, text := range texts {
		rule, err := ParseRule(text)
		if err != nil {
			return nil, fmt.Errorf("parse %s rule %d: %w", list, i+1, err)
		}

		rules[i] = rule
	}

	return rules, nil
}

// Closed returns a policy that denies every operation because its config is unavailable.
func Closed(generation uint64) *Policy {
	return &Policy{
		allow:      nil,
		deny:       nil,
		fixedDeny:  nil,
		generation: generation,
		closed:     true,
	}
}

// Name evaluates a normalized or user-provided domain name for the resolver.
func (p *Policy) Name(name string) Decision {
	if p.closed {
		return p.decision(VerdictDeny, ReasonConfigClosed, "")
	}

	normalized, err := NormalizeName(name)
	if err != nil {
		return p.decision(VerdictDeny, ReasonDefaultDeny, "")
	}

	if rule, ok := firstNameMatch(p.deny, normalized); ok {
		return p.decision(VerdictDeny, ReasonDenyRule, rule.String())
	}

	if rule, ok := firstNameMatch(p.allow, normalized); ok {
		return p.decision(VerdictAllow, ReasonAllowRule, rule.String())
	}

	return p.decision(VerdictDeny, ReasonDefaultDeny, "")
}

// Addr evaluates a numeric destination for fixed and IP rules.
func (p *Policy) Addr(dst netip.AddrPort) Decision {
	if p.closed {
		return p.decision(VerdictDeny, ReasonConfigClosed, "")
	}

	dst = normalizeAddrPort(dst)
	if p.fixedDeny != nil && p.fixedDeny(dst) {
		return p.decision(VerdictDeny, ReasonFixedDeny, "")
	}

	if rule, ok := firstAddrMatch(p.deny, dst.Addr()); ok {
		return p.decision(VerdictDeny, ReasonDenyRule, rule.String())
	}

	if rule, ok := firstAddrMatch(p.allow, dst.Addr()); ok {
		return p.decision(VerdictAllow, ReasonAllowRule, rule.String())
	}

	return p.decision(VerdictDeny, ReasonDefaultDeny, "")
}

// Flow evaluates fixed, deny, and allow rules for one flow.
func (p *Policy) Flow(flow Flow) Decision {
	if p.closed {
		return p.decision(VerdictDeny, ReasonConfigClosed, "")
	}

	dst := normalizeAddrPort(flow.Dst)
	if p.fixedDeny != nil && p.fixedDeny(dst) {
		return p.decision(VerdictDeny, ReasonFixedDeny, "")
	}

	names, unclassified := normalizeFlowNames(flow.Names)
	if len(flow.Names) == 0 &&
		flow.NameSource != "" &&
		flow.NameSource != "none" {
		unclassified = true
	}

	switch flow.Proto {
	case ProtoTCP:
		return p.tcpFlow(dst.Addr(), names, unclassified)
	case ProtoUDP:
		return p.udpFlow(dst.Addr(), names, unclassified)
	default:
		if rule, ok := firstFlowMatch(p.deny, dst.Addr(), names, true); ok {
			return p.decision(VerdictDeny, ReasonDenyRule, rule.String())
		}

		return p.decision(VerdictDeny, ReasonUnclassified, "")
	}
}

func (p *Policy) tcpFlow(addr netip.Addr, names []string, unclassified bool) Decision {
	if rule, ok := firstFlowMatch(p.deny, addr, names, true); ok {
		return p.decision(VerdictDeny, ReasonDenyRule, rule.String())
	}

	if !unclassified {
		unclassified = p.namesDisagree(names)
	}

	if rule, ok := firstFlowMatch(p.allow, addr, names, !unclassified); ok {
		return p.decision(VerdictAllow, ReasonAllowRule, rule.String())
	}

	if unclassified {
		return p.decision(VerdictDeny, ReasonUnclassified, "")
	}

	return p.decision(VerdictDeny, ReasonDefaultDeny, "")
}

func (p *Policy) udpFlow(addr netip.Addr, names []string, unclassified bool) Decision {
	if rule, ok := firstFlowMatch(p.deny, addr, names, true); ok {
		return p.decision(VerdictDeny, ReasonDenyRule, rule.String())
	}

	if rule, ok := firstAddrMatch(p.allow, addr); ok {
		return p.decision(VerdictAllow, ReasonAllowRule, rule.String())
	}

	if !unclassified {
		unclassified = p.namesDisagree(names)
	}

	if unclassified {
		return p.decision(VerdictDeny, ReasonUnclassified, "")
	}

	if p.namesVerdict(names) == VerdictAllow {
		return p.decision(VerdictDeny, ReasonUDPDomainOnly, "")
	}

	return p.decision(VerdictDeny, ReasonDefaultDeny, "")
}

func (p *Policy) namesDisagree(names []string) bool {
	if len(names) < 2 {
		return false
	}

	first := p.nameVerdict(names[0])
	for _, name := range names[1:] {
		if p.nameVerdict(name) != first {
			return true
		}
	}

	return false
}

func (p *Policy) namesVerdict(names []string) Verdict {
	if len(names) == 0 {
		return VerdictDeny
	}

	return p.nameVerdict(names[0])
}

func (p *Policy) nameVerdict(name string) Verdict {
	if _, ok := firstNameMatch(p.deny, name); ok {
		return VerdictDeny
	}

	if _, ok := firstNameMatch(p.allow, name); ok {
		return VerdictAllow
	}

	return VerdictDeny
}

func (p *Policy) decision(verdict Verdict, reason Reason, rule string) Decision {
	return Decision{
		Verdict:    verdict,
		Reason:     reason,
		Rule:       rule,
		Generation: p.generation,
	}
}

func normalizeAddrPort(dst netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(normalizeAddr(dst.Addr()), dst.Port())
}

func normalizeFlowNames(names []string) ([]string, bool) {
	if len(names) == 0 {
		return nil, false
	}

	normalized := make([]string, 0, len(names))
	unclassified := false

	for _, name := range names {
		value, err := NormalizeName(name)
		if err != nil {
			unclassified = true
			continue
		}

		normalized = append(normalized, value)
	}

	return normalized, unclassified
}

func firstNameMatch(rules []Rule, name string) (Rule, bool) {
	for _, rule := range rules {
		if rule.matchesName(name) {
			return rule, true
		}
	}

	return Rule{}, false
}

func firstAddrMatch(rules []Rule, addr netip.Addr) (Rule, bool) {
	for _, rule := range rules {
		if rule.matchesAddr(addr) {
			return rule, true
		}
	}

	return Rule{}, false
}

func firstFlowMatch(rules []Rule, addr netip.Addr, names []string, domains bool) (Rule, bool) {
	for _, rule := range rules {
		if rule.matchesAddr(addr) {
			return rule, true
		}

		if !domains || !rule.isDomain() {
			continue
		}

		if slices.ContainsFunc(names, rule.matchesName) {
			return rule, true
		}
	}

	return Rule{}, false
}
