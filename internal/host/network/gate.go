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

type gate struct {
	mode   string
	mu     sync.Mutex
	grants map[netip.Addr]time.Time
}

func newGate(mode string) *gate {
	return &gate{mode: mode, mu: sync.Mutex{}, grants: make(map[netip.Addr]time.Time)}
}

func (g *gate) remember(answer *dns.Msg, now time.Time) {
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

	now = now.Round(0)

	g.mu.Lock()
	defer g.mu.Unlock()

	for ip, expires := range g.grants {
		if !now.Before(expires) {
			delete(g.grants, ip)
		}
	}

	paths := answerPaths(answer)

	for _, rr := range answer.Answer {
		if rr == nil || rr.Header().Class != dns.ClassINET || rr.Header().Rrtype != question.Qtype {
			continue
		}

		ttl, reachable := paths[strings.ToLower(rr.Header().Name)]
		if !reachable {
			continue
		}

		ip := answerAddress(rr)
		if !ip.IsValid() {
			continue
		}

		ttl = min(ttl, rr.Header().Ttl)
		expires := now.Add(time.Duration(max(60, min(ttl, 3600))) * time.Second)

		ip = ip.Unmap()
		if expires.After(g.grants[ip]) {
			g.grants[ip] = expires
		}
	}
}

func answerPaths(answer *dns.Msg) map[string]uint32 {
	paths := map[string]uint32{strings.ToLower(answer.Question[0].Name): ^uint32(0)}
	for range len(answer.Answer) {
		changed := false

		for _, rr := range answer.Answer {
			cname, ok := rr.(*dns.CNAME)
			if !ok || cname.Hdr.Class != dns.ClassINET {
				continue
			}

			ttl, reachable := paths[strings.ToLower(cname.Hdr.Name)]
			if !reachable {
				continue
			}

			if _, valid := dns.IsDomainName(cname.Target); !valid {
				continue
			}

			target := strings.ToLower(cname.Target)
			ttl = min(ttl, cname.Hdr.Ttl)

			previous, exists := paths[target]
			if !exists || ttl > previous {
				paths[target] = ttl
				changed = true
			}
		}

		if !changed {
			break
		}
	}

	return paths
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
	ip = ip.Unmap()
	if excludedAddress(ip) {
		return false
	}

	if g.mode == "all" {
		return true
	}

	if g.mode != "hostnames" {
		return false
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	return now.Round(0).Before(g.grants[ip])
}

func excludedAddress(ip netip.Addr) bool {
	return !ip.IsValid() || ip.Zone() != "" || ip.IsLoopback() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip == netip.MustParseAddr("fd00:ec2::254") || ip == netip.MustParseAddr("100.100.100.200") ||
		ip == netip.MustParseAddr("10.200.0.1") || ip == netip.MustParseAddr("fd00:5b58::1")
}

func (g *gate) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	destination, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, fmt.Errorf("parse egress destination: %w", err)
	}

	if !g.allows(destination.Addr(), time.Now()) {
		return nil, fmt.Errorf("excluded egress destination %s", address)
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, fmt.Errorf("dial egress: %w", err)
	}

	return conn, nil
}
