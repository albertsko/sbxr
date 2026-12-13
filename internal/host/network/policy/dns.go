package policy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"

	"github.com/miekg/dns"
)

func unpack(packet []byte) (*dns.Msg, error) {
	var h dns.Header
	if _, err := binary.Decode(packet, binary.BigEndian, &h); err != nil {
		return nil, fmt.Errorf("decode DNS header: %w", err)
	}

	if h.Qdcount != 1 || len(packet) > dns.MaxMsgSize {
		return nil, errors.New("expected a single DNS question")
	}

	var msg dns.Msg
	if err := msg.Unpack(packet); err != nil {
		return nil, fmt.Errorf("unpack DNS message: %w", err)
	}

	// Unpack tolerates missing sections. Never grant from a partial answer.
	if len(msg.Question) != 1 || len(msg.Answer) != int(h.Ancount) ||
		len(msg.Ns) != int(h.Nscount) || len(msg.Extra) != int(h.Arcount) {
		return nil, errors.New("incomplete DNS message")
	}

	if msg.Opcode != dns.OpcodeQuery || msg.Question[0].Qclass != dns.ClassINET {
		return nil, errors.New("expected an Internet DNS query")
	}

	return &msg, nil
}

func addresses(q dns.Question, answer []dns.RR) (map[netip.Addr]uint32, error) {
	owners := make(map[string][]dns.RR)

	for _, rr := range answer {
		if rr.Header().Class == dns.ClassINET {
			name := dns.CanonicalName(rr.Header().Name)
			owners[name] = append(owners[name], rr)
		}
	}

	name := dns.CanonicalName(q.Name)
	ttl := uint32(math.MaxUint32)

	for {
		records, seen := owners[name]
		if seen && records == nil {
			return nil, errors.New("DNS alias loop")
		}

		owners[name] = nil

		next, remaining, err := alias(records, ttl)
		if err != nil {
			return nil, err
		}

		if next == "" {
			return terminal(q.Qtype, records, ttl), nil
		}

		name, ttl = next, remaining
	}
}

func alias(records []dns.RR, ttl uint32) (string, uint32, error) {
	var (
		target  string
		address bool
	)

	for _, rr := range records {
		switch r := rr.(type) {
		case *dns.A, *dns.AAAA:
			address = true
		case *dns.CNAME:
			name := dns.CanonicalName(r.Target)
			if target != "" && target != name {
				return "", 0, errors.New("conflicting DNS aliases")
			}

			target = name
			ttl = min(ttl, r.Hdr.Ttl)
		}
	}

	if target != "" && address {
		return "", 0, errors.New("DNS alias also has an address")
	}

	return target, ttl, nil
}

func terminal(kind uint16, records []dns.RR, ttl uint32) map[netip.Addr]uint32 {
	grants := make(map[netip.Addr]uint32)

	for _, rr := range records {
		if rr.Header().Rrtype != kind {
			continue
		}

		var ip netip.Addr

		switch r := rr.(type) {
		case *dns.A:
			ip, _ = netip.AddrFromSlice(r.A)
		case *dns.AAAA:
			ip, _ = netip.AddrFromSlice(r.AAAA)
		}

		ip = ip.Unmap()
		if !destination(ip) {
			continue
		}

		remaining := min(ttl, rr.Header().Ttl)
		if old, ok := grants[ip]; !ok || remaining < old {
			grants[ip] = remaining
		}
	}

	return grants
}
