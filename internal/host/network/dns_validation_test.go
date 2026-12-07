package network

import (
	"net/netip"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
)

func TestDNSMalformedAddressRejectsSiblings(t *testing.T) {
	t.Parallel()

	for _, kind := range []uint16{dns.TypeA, dns.TypeAAAA} {
		t.Run(dns.TypeToString[kind], func(t *testing.T) {
			t.Parallel()
			endpoint := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
				answer := new(dns.Msg).SetReply(q)
				valid, _ := dns.NewRR("bad.example. 60 IN A 192.0.2.7")
				hdr := dns.RR_Header{Name: "bad.example.", Rrtype: kind, Class: dns.ClassINET, Ttl: 60}

				var malformed dns.RR = &dns.A{Hdr: hdr}
				if kind == dns.TypeAAAA {
					malformed = &dns.AAAA{Hdr: hdr}
				}

				answer.Answer = []dns.RR{valid, malformed}
				_ = w.WriteMsg(answer)
			})
			service := &dnsService{gate: newGate("hostnames"), config: vm.DNS{Mode: dnsTestHost}}
			service.publish(dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpoint}}})

			answer := resolveRefreshQuery(t, service, "bad.example.")
			if answer.Rcode != dns.RcodeServerFailure {
				t.Errorf("malformed answer delivered: %v", answer)
			}

			if service.gate.allows(netip.MustParseAddr("192.0.2.7"), time.Now()) {
				t.Error("malformed sibling installed grant")
			}
		})
	}
}

func TestDNSModesWithoutGrants(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{allMode, noneMode} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			g := newGate(mode)
			g.remember(grantAnswer(t, "example.test.", dns.TypeA, "example.test. 60 IN A 192.0.2.7"), time.Now())

			if len(g.grants) != 0 {
				t.Fatal("mode retained unused DNS grants")
			}
		})
	}
}
