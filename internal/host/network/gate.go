package network

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

var (
	ec2MetadataAddress   = netip.MustParseAddr("fd00:ec2::254")
	cloudMetadataAddress = netip.MustParseAddr("100.100.100.200")
	gatewayIPv4          = netip.MustParseAddr("10.200.0.1")
	gatewayIPv6          = netip.MustParseAddr("fd00:5b58::1")
)

type nameGrant struct {
	host string
	ip   netip.Addr
}

const (
	egressHostnames = "hostnames"
	egressAll       = "all"
)

type gate struct {
	credentialHosts map[string]bool
	dialPhysical    func(context.Context, string, string) (net.Conn, error)
	names           map[nameGrant]time.Time
	dnsPending      bool
	mode            string
	mu              sync.Mutex
	grants          map[netip.Addr]time.Time
}

func newGate(mode string, hosts ...string) *gate {
	configured := make(map[string]bool, len(hosts))
	for _, host := range hosts {
		configured[host] = true
	}

	return &gate{
		credentialHosts: configured,
		dialPhysical:    (&net.Dialer{}).DialContext,
		names:           make(map[nameGrant]time.Time),
		dnsPending:      false,
		mode:            mode,
		mu:              sync.Mutex{},
		grants:          make(map[netip.Addr]time.Time),
	}
}

func (g *gate) remember(answer *dns.Msg, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.rememberLocked(answer, now)
}

func (g *gate) rememberLocked(answer *dns.Msg, now time.Time) {
	// Without credential rules, mode all needs no DNS grants.
	if g.mode != egressHostnames && g.mode != egressAll {
		return
	}

	if g.mode == egressAll && len(g.credentialHosts) == 0 {
		return
	}

	if answer == nil || !answer.Response || answer.Truncated || answer.Rcode != dns.RcodeSuccess ||
		answer.Opcode != dns.OpcodeQuery || len(answer.Question) != 1 {
		return
	}

	question := answer.Question[0]
	if question.Qclass != dns.ClassINET || (question.Qtype != dns.TypeA && question.Qtype != dns.TypeAAAA) {
		return
	}

	if _, valid := dns.IsDomainName(question.Name); !valid {
		return
	}

	host := ""
	if len(g.credentialHosts) != 0 {
		host = strings.TrimSuffix(grantName(question.Name), ".")
	}

	configured := g.credentialHosts[host]
	if g.mode == egressAll && !configured {
		return
	}

	records, pathTTL := answerRecords(answer)
	grants := make(map[netip.Addr]time.Time)
	now = now.Round(0)

	for _, rr := range records {
		if rr.Header().Rrtype != question.Qtype {
			continue
		}

		ip := answerAddress(rr).Unmap()
		if !ip.IsValid() {
			continue
		}

		ttl := min(pathTTL, rr.Header().Ttl)

		expires := now.Add(time.Duration(max(60, min(ttl, 3600))) * time.Second)
		if expires.After(grants[ip]) {
			grants[ip] = expires
		}
	}

	g.expireLocked(now)

	for ip, expires := range grants {
		key := nameGrant{host: host, ip: ip}
		if configured && expires.After(g.names[key]) {
			g.names[key] = expires
		}

		if g.mode == egressHostnames && expires.After(g.grants[ip]) {
			g.grants[ip] = expires
		}
	}
}

func (g *gate) expireLocked(now time.Time) {
	for ip, expires := range g.grants {
		if !now.Before(expires) {
			delete(g.grants, ip)
		}
	}

	for key, expires := range g.names {
		if !now.Before(expires) {
			delete(g.names, key)
		}
	}
}

func answerRecords(answer *dns.Msg) ([]dns.RR, uint32) {
	owners := make(map[string][]dns.RR)

	for _, rr := range answer.Answer {
		if rr == nil || rr.Header().Class != dns.ClassINET {
			continue
		}

		owner := grantName(rr.Header().Name)
		if owner == "" {
			continue
		}

		owners[owner] = append(owners[owner], rr)
	}

	visited := make(map[string]bool)

	owner := grantName(answer.Question[0].Name)
	if owner == "" {
		return nil, 0
	}

	ttl := ^uint32(0)

	for !visited[owner] {
		visited[owner] = true
		records := owners[owner]

		target, aliasTTL, valid := aliasTarget(records)
		if !valid {
			return nil, 0
		}

		if target == "" {
			return records, ttl
		}

		ttl = min(ttl, aliasTTL)
		owner = target
	}

	return nil, 0
}

func aliasTarget(records []dns.RR) (string, uint32, bool) {
	target := ""
	ttl := ^uint32(0)
	hasAddress := false

	for _, rr := range records {
		if rr.Header().Rrtype == dns.TypeA || rr.Header().Rrtype == dns.TypeAAAA {
			hasAddress = true
		}

		cname, ok := rr.(*dns.CNAME)
		if !ok {
			continue
		}

		if _, valid := dns.IsDomainName(cname.Target); !valid {
			return "", 0, false
		}

		next := grantName(cname.Target)
		if next == "" {
			return "", 0, false
		}

		if target != "" && target != next {
			return "", 0, false
		}

		target = next
		ttl = min(ttl, cname.Hdr.Ttl)
	}

	return target, ttl, target == "" || !hasAddress
}

func answerAddress(rr dns.RR) netip.Addr {
	switch record := rr.(type) {
	case *dns.A:
		ip, _ := netip.AddrFromSlice(record.A.To4())
		return ip
	case *dns.AAAA:
		if len(record.AAAA) != net.IPv6len {
			return netip.Addr{}
		}

		ip, _ := netip.AddrFromSlice(record.AAAA)

		return ip
	default:
		return netip.Addr{}
	}
}

func (g *gate) allows(ip netip.Addr, now time.Time) bool {
	if ip.Zone() != "" {
		return false
	}

	ip = ip.Unmap()
	if excludedAddress(ip) {
		return false
	}

	if g.mode == egressAll {
		return true
	}

	if g.mode != egressHostnames {
		return false
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	return !g.dnsPending && now.Round(0).Before(g.grants[ip])
}

func excludedAddress(ip netip.Addr) bool {
	return !ip.IsValid() || ip.Zone() != "" || ip.IsLoopback() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip == ec2MetadataAddress || ip == cloudMetadataAddress ||
		ip == gatewayIPv4 || ip == gatewayIPv6
}

func (g *gate) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	destination, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, fmt.Errorf("parse egress destination: %w", err)
	}

	if !g.allows(destination.Addr(), time.Now()) {
		return nil, fmt.Errorf("excluded egress destination %s", address)
	}

	conn, err := g.dialPhysical(ctx, network, address)
	if err != nil {
		return nil, fmt.Errorf("dial egress: %w", err)
	}

	return conn, nil
}

func (g *gate) allowsName(host string, ip netip.Addr, now time.Time) bool {
	if ip.Zone() != "" || excludedAddress(ip.Unmap()) || (g.mode != egressAll && g.mode != egressHostnames) {
		return false
	}

	normalized := []byte(strings.TrimSuffix(host, "."))
	for i, char := range normalized {
		if char >= 128 {
			return false
		}

		if char >= 'A' && char <= 'Z' {
			normalized[i] += 'a' - 'A'
		}
	}

	host = string(normalized)

	g.mu.Lock()
	defer g.mu.Unlock()

	return !g.dnsPending && now.Round(0).Before(g.names[nameGrant{host: host, ip: ip.Unmap()}])
}

// grantName canonicalizes decoded labels while preserving escaped label separators.
func grantName(name string) string {
	var wire [255]byte

	end, err := dns.PackDomainName(dns.Fqdn(name), wire[:], 0, nil, false)
	if err != nil {
		return ""
	}

	for i := range end {
		if wire[i] >= 'A' && wire[i] <= 'Z' {
			wire[i] += 'a' - 'A'
		}
	}

	canonical, _, err := dns.UnpackDomainName(wire[:end], 0)
	if err != nil {
		return ""
	}

	return canonical
}
