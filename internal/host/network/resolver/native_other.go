//go:build !darwin

package resolver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/miekg/dns"
)

// LookupNetIP exposes no TTL, so never issue a reusable grant for these answers.
func nativeQuery(ctx context.Context, query *dns.Msg) ([]byte, error) {
	q := query.Question[0]
	reply := new(dns.Msg).SetReply(query)
	network := "ip4"

	switch q.Qtype {
	case dns.TypeAAAA:
		network = "ip6"
	case dns.TypeA:
	default:
		return nil, errors.New("system address lookup requires A or AAAA")
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	ips, err := net.DefaultResolver.LookupNetIP(ctx, network, q.Name)
	if err != nil {
		if e, ok := errors.AsType[*net.DNSError](err); ok && e.IsNotFound {
			reply.Rcode = dns.RcodeNameError
			return pack(reply)
		}

		return nil, fmt.Errorf("system DNS lookup: %w", err)
	}

	var header dns.RR_Header

	header.Name, header.Rrtype, header.Class = q.Name, q.Qtype, q.Qclass

	for _, ip := range ips {
		if q.Qtype == dns.TypeAAAA {
			reply.Answer = append(reply.Answer, &dns.AAAA{Hdr: header, AAAA: ip.AsSlice()})
			continue
		}

		reply.Answer = append(reply.Answer, &dns.A{Hdr: header, A: ip.AsSlice()})
	}

	return pack(reply)
}
