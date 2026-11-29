package resolver

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/miekg/dns"
)

const maxAliasHops = 32

type nameDecision struct {
	allow  bool
	reason string
	rule   string
}

type filterResult struct {
	names     []string
	addresses []netip.Addr
	ttl       time.Duration
	refused   bool
	reason    string
	rule      string
	err       error
}

type rrsetKey struct {
	name   string
	rrtype uint16
	class  uint16
}

type ttlMinimum struct {
	value time.Duration
	set   bool
}

func filterAnswer(
	response *dns.Msg,
	question dns.Question,
	original nameDecision,
	decideName func(string) (bool, string, string),
	decideAddr func(netip.Addr) (bool, string, string),
) filterResult {
	rewriteECH(response)

	names, terminal, aliasTTL, err := answerChain(response.Answer, question)
	if err != nil {
		return filterError(err)
	}

	for _, name := range names[1:] {
		allowed, reason, rule := decideName(name)
		if hardDeny(allowed, reason) {
			return refusedFilter(reason, rule)
		}
	}

	addresses, addressTTL := relevantAddresses(response.Answer, question.Qtype, terminal)
	ttl := aliasTTL
	ttl.includeMinimum(addressTTL)

	for _, addr := range addresses {
		allowed, reason, rule := decideAddr(addr)
		if hardDeny(allowed, reason) {
			return refusedFilter(reason, rule)
		}

		if !original.allow && !allowed {
			return refusedFilter(reason, rule)
		}
	}

	if !original.allow && len(addresses) == 0 {
		return refusedFilter(original.reason, original.rule)
	}

	var result filterResult

	result.names = names
	result.addresses = addresses
	result.ttl = ttl.duration()

	return result
}

func filterError(err error) filterResult {
	var result filterResult

	result.err = err

	return result
}

func refusedFilter(reason, rule string) filterResult {
	var result filterResult

	result.refused = true
	result.reason = reason
	result.rule = rule

	return result
}

func answerChain(
	answers []dns.RR,
	question dns.Question,
) ([]string, string, ttlMinimum, error) {
	current := canonicalName(question.Name)
	names := []string{current}
	seen := map[string]struct{}{current: {}}

	var minimum ttlMinimum

	for range maxAliasHops {
		target, ttl, found, err := nextAlias(answers, question.Qtype, current)
		if err != nil {
			return nil, "", ttlMinimum{}, err
		}

		if !found {
			return names, current, minimum, nil
		}

		minimum.include(ttl)

		if _, ok := seen[target]; ok {
			return nil, "", ttlMinimum{}, fmt.Errorf(
				"%w: alias loop at %s",
				ErrInvalidResponse,
				target,
			)
		}

		seen[target] = struct{}{}
		names = append(names, target)
		current = target
	}

	return nil, "", ttlMinimum{}, fmt.Errorf(
		"%w: alias chain exceeds %d hops",
		ErrInvalidResponse,
		maxAliasHops,
	)
}

func nextAlias(
	answers []dns.RR,
	qtype uint16,
	current string,
) (string, uint32, bool, error) {
	targets := make(map[string]struct{})

	var (
		minimumTTL uint32
		ttlSet     bool
	)

	addTarget := func(target string, ttl uint32) error {
		if _, ok := dns.IsDomainName(dns.Fqdn(target)); !ok {
			return fmt.Errorf("%w: invalid alias target %q", ErrInvalidResponse, target)
		}

		target = canonicalName(target)
		targets[target] = struct{}{}

		if !ttlSet || ttl < minimumTTL {
			minimumTTL = ttl
			ttlSet = true
		}

		return nil
	}

	for _, record := range answers {
		cname, ok := record.(*dns.CNAME)
		if !ok || canonicalName(cname.Hdr.Name) != current {
			continue
		}

		if err := addTarget(cname.Target, cname.Hdr.Ttl); err != nil {
			return "", 0, false, err
		}
	}

	for _, record := range answers {
		target, ttl, ok := svcbAlias(record, qtype, current)
		if !ok {
			continue
		}

		if err := addTarget(target, ttl); err != nil {
			return "", 0, false, err
		}
	}

	dnameTarget, dnameTTLs, foundDNAME, err := matchingDNAME(answers, current)
	if err != nil {
		return "", 0, false, err
	}

	if foundDNAME {
		for _, ttl := range dnameTTLs {
			if err := addTarget(dnameTarget, ttl); err != nil {
				return "", 0, false, err
			}
		}
	}

	if len(targets) == 0 {
		return "", 0, false, nil
	}

	if len(targets) != 1 {
		return "", 0, false, fmt.Errorf(
			"%w: conflicting aliases for %s",
			ErrInvalidResponse,
			current,
		)
	}

	for target := range targets {
		return target, minimumTTL, true, nil
	}

	return "", 0, false, errors.New("unreachable empty alias set")
}

func svcbAlias(record dns.RR, qtype uint16, current string) (string, uint32, bool) {
	switch typed := record.(type) {
	case *dns.HTTPS:
		if qtype != dns.TypeHTTPS && qtype != dns.TypeANY {
			return "", 0, false
		}

		if typed.Priority != 0 || canonicalName(typed.Hdr.Name) != current {
			return "", 0, false
		}

		return typed.Target, typed.Hdr.Ttl, true
	case *dns.SVCB:
		if qtype != dns.TypeSVCB && qtype != dns.TypeANY {
			return "", 0, false
		}

		if typed.Priority != 0 || canonicalName(typed.Hdr.Name) != current {
			return "", 0, false
		}

		return typed.Target, typed.Hdr.Ttl, true
	default:
		return "", 0, false
	}
}

func matchingDNAME(
	answers []dns.RR,
	current string,
) (string, []uint32, bool, error) {
	longestOwner := ""
	found := false
	targets := make(map[string]struct{})

	var ttls []uint32

	for _, record := range answers {
		dname, ok := record.(*dns.DNAME)
		if !ok {
			continue
		}

		owner := canonicalName(dname.Hdr.Name)
		if !isStrictSubdomain(current, owner) {
			continue
		}

		if found && len(owner) < len(longestOwner) {
			continue
		}

		if !found || len(owner) > len(longestOwner) {
			longestOwner = owner
			targets = make(map[string]struct{})
			ttls = ttls[:0]
			found = true
		}

		target, err := applyDNAME(current, owner, canonicalName(dname.Target))
		if err != nil {
			return "", nil, false, err
		}

		targets[target] = struct{}{}

		ttls = append(ttls, dname.Hdr.Ttl)
	}

	if !found {
		return "", nil, false, nil
	}

	if len(targets) != 1 {
		return "", nil, false, fmt.Errorf(
			"%w: conflicting DNAME records for %s",
			ErrInvalidResponse,
			longestOwner,
		)
	}

	for target := range targets {
		return target, ttls, true, nil
	}

	return "", nil, false, errors.New("unreachable empty DNAME set")
}

func isStrictSubdomain(name, suffix string) bool {
	if suffix == "" {
		return name != ""
	}

	return name != suffix && strings.HasSuffix(name, "."+suffix)
}

func applyDNAME(name, owner, target string) (string, error) {
	prefix := strings.TrimSuffix(name, owner)
	prefix = strings.TrimSuffix(prefix, ".")

	result := target
	if prefix != "" && target != "" {
		result = prefix + "." + target
	} else if prefix != "" {
		result = prefix
	}

	if _, ok := dns.IsDomainName(dns.Fqdn(result)); !ok {
		return "", fmt.Errorf("%w: DNAME result %q is invalid", ErrInvalidResponse, result)
	}

	return canonicalName(result), nil
}

func relevantAddresses(
	answers []dns.RR,
	qtype uint16,
	terminal string,
) ([]netip.Addr, ttlMinimum) {
	seen := make(map[netip.Addr]struct{})
	addresses := make([]netip.Addr, 0)

	var minimum ttlMinimum

	add := func(addr netip.Addr, ttl uint32) {
		if !addr.IsValid() {
			return
		}

		addr = addr.Unmap()
		if _, ok := seen[addr]; !ok {
			seen[addr] = struct{}{}
			addresses = append(addresses, addr)
		}

		minimum.include(ttl)
	}

	for _, record := range answers {
		if canonicalName(record.Header().Name) != terminal {
			continue
		}

		switch typed := record.(type) {
		case *dns.A:
			addr, ok := netip.AddrFromSlice(typed.A)
			if ok {
				add(addr, typed.Hdr.Ttl)
			}
		case *dns.AAAA:
			addr, ok := netip.AddrFromSlice(typed.AAAA)
			if ok {
				add(addr, typed.Hdr.Ttl)
			}
		case *dns.HTTPS:
			if qtype == dns.TypeHTTPS || qtype == dns.TypeANY {
				addSVCBHints(typed.Value, typed.Hdr.Ttl, add)
			}
		case *dns.SVCB:
			if qtype == dns.TypeSVCB || qtype == dns.TypeANY {
				addSVCBHints(typed.Value, typed.Hdr.Ttl, add)
			}
		}
	}

	slices.SortFunc(addresses, netip.Addr.Compare)

	return addresses, minimum
}

func addSVCBHints(values []dns.SVCBKeyValue, ttl uint32, add func(netip.Addr, uint32)) {
	for _, value := range values {
		switch typed := value.(type) {
		case *dns.SVCBIPv4Hint:
			for _, hint := range typed.Hint {
				addr, ok := netip.AddrFromSlice(hint)
				if ok {
					add(addr, ttl)
				}
			}
		case *dns.SVCBIPv6Hint:
			for _, hint := range typed.Hint {
				addr, ok := netip.AddrFromSlice(hint)
				if ok {
					add(addr, ttl)
				}
			}
		}
	}
}

func rewriteECH(response *dns.Msg) {
	changed := make(map[rrsetKey]struct{})

	for _, section := range [][]dns.RR{response.Answer, response.Ns, response.Extra} {
		for _, record := range section {
			if stripECH(record) {
				header := record.Header()
				changed[rrsetKey{
					name:   canonicalName(header.Name),
					rrtype: header.Rrtype,
					class:  header.Class,
				}] = struct{}{}
			}
		}
	}

	if len(changed) == 0 {
		return
	}

	response.Answer = dropChangedSignatures(response.Answer, changed)
	response.Ns = dropChangedSignatures(response.Ns, changed)
	response.Extra = dropChangedSignatures(response.Extra, changed)
	response.AuthenticatedData = false
}

func stripECH(record dns.RR) bool {
	switch typed := record.(type) {
	case *dns.HTTPS:
		values, changed := stripECHValues(typed.Value)
		typed.Value = values

		return changed
	case *dns.SVCB:
		values, changed := stripECHValues(typed.Value)
		typed.Value = values

		return changed
	default:
		return false
	}
}

func stripECHValues(values []dns.SVCBKeyValue) ([]dns.SVCBKeyValue, bool) {
	filtered := make([]dns.SVCBKeyValue, 0, len(values))
	changed := false

	for _, value := range values {
		if value.Key() == dns.SVCB_ECHCONFIG {
			changed = true
			continue
		}

		mandatory, ok := value.(*dns.SVCBMandatory)
		if !ok {
			filtered = append(filtered, value)
			continue
		}

		codes := make([]dns.SVCBKey, 0, len(mandatory.Code))
		for _, code := range mandatory.Code {
			if code == dns.SVCB_ECHCONFIG {
				changed = true
				continue
			}

			codes = append(codes, code)
		}

		if len(codes) == 0 {
			if len(codes) != len(mandatory.Code) {
				continue
			}

			filtered = append(filtered, value)

			continue
		}

		mandatory.Code = codes
		filtered = append(filtered, mandatory)
	}

	return filtered, changed
}

func dropChangedSignatures(records []dns.RR, changed map[rrsetKey]struct{}) []dns.RR {
	filtered := records[:0]
	for _, record := range records {
		signature, ok := record.(*dns.RRSIG)
		if !ok {
			filtered = append(filtered, record)
			continue
		}

		key := rrsetKey{
			name:   canonicalName(signature.Hdr.Name),
			rrtype: signature.TypeCovered,
			class:  signature.Hdr.Class,
		}
		if _, ok := changed[key]; ok {
			continue
		}

		filtered = append(filtered, signature)
	}

	return filtered
}

func (m *ttlMinimum) include(ttl uint32) {
	duration := time.Duration(ttl) * time.Second
	if !m.set || duration < m.value {
		m.value = duration
		m.set = true
	}
}

func (m *ttlMinimum) includeMinimum(other ttlMinimum) {
	if !other.set {
		return
	}

	if !m.set || other.value < m.value {
		*m = other
	}
}

func (m *ttlMinimum) duration() time.Duration {
	if !m.set {
		return 0
	}

	return min(m.value, maxBindingTTL)
}
