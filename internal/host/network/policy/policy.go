// Package policy authorizes DNS queries and outbound connections for one VM.
package policy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"sync"
	"time"

	"github.com/miekg/dns"

	"github.com/albertsko/sbxr/internal/host/config"
)

const Gateway = "192.168.127.1"

const unrestricted = "all"

type Resolver interface {
	Resolve(ctx context.Context, route string, packet []byte) ([]byte, error)
}

type grant struct {
	host string
	ip   netip.Addr
}

type Policy struct {
	resolver Resolver
	egress   string
	route    string
	allowed  map[string]bool
	private  []string

	mu         sync.Mutex
	generation uint64
	grants     map[grant]time.Time
	latest     map[netip.Addr]time.Time
	nextSweep  time.Time
}

func New(settings config.Settings, resolver Resolver) *Policy {
	p := new(Policy)
	p.resolver = resolver
	p.egress = settings.Egress
	p.route = settings.DNS
	p.allowed = make(map[string]bool)
	p.grants = make(map[grant]time.Time)
	p.latest = make(map[netip.Addr]time.Time)

	for _, name := range settings.AllowedDomains {
		p.allowed[dns.CanonicalName(name)] = true
	}

	for _, name := range settings.PrivateDomains {
		p.private = append(p.private, dns.CanonicalName(name))
	}

	return p
}

func destination(ip netip.Addr) bool {
	// Link-local metadata addresses are not global unicast. Alibaba, AWS and
	// Google also expose metadata on shared IPv4 space or unique-local IPv6.
	return ip.IsGlobalUnicast() && ip.Zone() == "" &&
		ip != netip.MustParseAddr(Gateway) &&
		ip != netip.MustParseAddr("100.100.100.200") &&
		ip != netip.MustParseAddr("fd00:ec2::254") &&
		ip != netip.MustParseAddr("fd20:ce::254")
}

func (p *Policy) Allow(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !destination(ip) {
		return false
	}

	if p.egress == unrestricted {
		return true
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	return time.Now().Before(p.latest[ip])
}

// Granted requires a live answer for the original question, even for direct IP egress.
func (p *Policy) Granted(host string, ip netip.Addr) bool {
	key := grant{host: dns.CanonicalName(host), ip: ip.Unmap()}

	p.mu.Lock()
	defer p.mu.Unlock()

	return time.Now().Before(p.grants[key])
}

// Invalidate also prevents replies from the previous route restoring grants.
func (p *Policy) Invalidate() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.generation++
	clear(p.grants)
	clear(p.latest)
}

func (p *Policy) authorize(name string) (string, bool) {
	switch p.egress {
	case "hostnames", unrestricted:
	case "allowlist":
		if !p.allowed[dns.CanonicalName(name)] {
			return "", false
		}
	default:
		return "", false
	}

	for _, suffix := range p.private {
		if dns.IsSubDomain(suffix, name) {
			return "host", true
		}
	}

	return p.route, true
}

func (p *Policy) DNS(ctx context.Context, packet []byte) ([]byte, error) {
	query, err := unpack(packet)
	if err != nil {
		return nil, err
	}

	if query.Response || query.Truncated || len(query.Answer)+len(query.Ns) != 0 {
		return nil, errors.New("invalid DNS query")
	}

	q := query.Question[0]

	route, ok := p.authorize(q.Name)
	if !ok {
		reply, err := new(dns.Msg).SetRcode(query, dns.RcodeRefused).Pack()
		if err != nil {
			return nil, fmt.Errorf("pack DNS refusal: %w", err)
		}

		return reply, nil
	}

	var generation uint64

	selected := func() {
		p.mu.Lock()
		generation = p.generation
		p.mu.Unlock()
	}

	var response []byte
	if dynamic, ok := p.resolver.(interface {
		ResolveSelected(context.Context, string, []byte, func()) ([]byte, error)
	}); ok {
		response, err = dynamic.ResolveSelected(ctx, route, packet, selected)
	} else {
		selected()

		response, err = p.resolver.Resolve(ctx, route, packet)
	}

	if err != nil {
		return nil, fmt.Errorf("resolve via %s: %w", route, err)
	}

	received := time.Now()

	reply, err := unpack(response)
	if err != nil {
		return nil, err
	}

	if !reply.Response || reply.Id != query.Id || reply.Question[0] != q {
		return nil, errors.New("DNS response does not match query")
	}

	if reply.Truncated || reply.Rcode != dns.RcodeSuccess {
		return response, nil
	}

	grants, err := addresses(q, reply.Answer)
	if err != nil {
		return nil, err
	}

	if len(grants) > 0 {
		p.record(generation, dns.CanonicalName(q.Name), received, grants)
	}

	return response, nil
}

func (p *Policy) record(generation uint64, host string, received time.Time, grants map[netip.Addr]uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if generation != p.generation {
		return
	}

	now := time.Now()

	// Bound owner memory even when a guest controls an authoritative zone.
	const limit = 65536
	if len(p.grants)+len(grants) > limit && !now.Before(p.nextSweep) {
		p.nextSweep = now.Add(time.Second)
		maps.DeleteFunc(p.grants, func(_ grant, until time.Time) bool {
			return !now.Before(until)
		})
		maps.DeleteFunc(p.latest, func(_ netip.Addr, until time.Time) bool {
			return !now.Before(until)
		})
	}

	for ip, ttl := range grants {
		if ttl == 0 {
			continue
		}

		key := grant{host: host, ip: ip}
		if len(p.grants) >= limit && p.grants[key].IsZero() {
			continue
		}

		until := received.Add(time.Duration(ttl) * time.Second)
		if until.After(p.grants[key]) {
			p.grants[key] = until
		}

		if until.After(p.latest[ip]) {
			p.latest[ip] = until
		}
	}
}
