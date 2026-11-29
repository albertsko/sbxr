package resolver

import (
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/miekg/dns"
)

func FuzzFilterAnswer(f *testing.F) {
	f.Add(packFuzzMessage(&dns.Msg{
		Response:          true,
		AuthenticatedData: true,
		Question: []dns.Question{{
			Name:   "seed.test.",
			Qtype:  dns.TypeA,
			Qclass: dns.ClassINET,
		}},
		Answer: []dns.RR{
			aRecord("seed.test", "192.0.2.1", 60),
		},
	}))
	f.Add(packFuzzMessage(&dns.Msg{
		Response:          true,
		AuthenticatedData: true,
		Question: []dns.Question{{
			Name:   "ech.test.",
			Qtype:  dns.TypeHTTPS,
			Qclass: dns.ClassINET,
		}},
		Answer: []dns.RR{
			httpsRecord(
				"ech.test",
				1,
				".",
				60,
				&dns.SVCBMandatory{Code: []dns.SVCBKey{
					dns.SVCB_ALPN,
					dns.SVCB_ECHCONFIG,
				}},
				&dns.SVCBAlpn{Alpn: []string{"h2"}},
				&dns.SVCBECHConfig{ECH: []byte{0, 2, 0xfe, 0x0d}},
				&dns.SVCBIPv4Hint{Hint: []net.IP{net.ParseIP("192.0.2.2").To4()}},
			),
			rrsigRecord("ech.test", dns.TypeHTTPS),
		},
	}))
	f.Add([]byte{0})

	f.Fuzz(func(t *testing.T, wire []byte) {
		message := new(dns.Msg)
		if err := message.Unpack(wire); err != nil || len(message.Question) != 1 {
			return
		}

		question := message.Question[0]

		result := filterAnswer(
			message,
			question,
			nameDecision{allow: true, reason: testReasonAllow},
			func(string) (bool, string, string) {
				return true, testReasonAllow, ""
			},
			func(netip.Addr) (bool, string, string) {
				return true, testReasonAllow, ""
			},
		)
		if result.err != nil || result.refused {
			return
		}

		output, err := message.Pack()
		if err != nil {
			t.Fatalf("pack filtered message: %v", err)
		}

		reparsed := new(dns.Msg)
		if err := reparsed.Unpack(output); err != nil {
			t.Fatalf("unpack filtered message: %v", err)
		}

		for _, section := range [][]dns.RR{reparsed.Answer, reparsed.Ns, reparsed.Extra} {
			for _, record := range section {
				values := svcbValues(record)
				for _, value := range values {
					if value.Key() == dns.SVCB_ECHCONFIG {
						t.Fatal("filtered message contains ECH")
					}

					mandatory, ok := value.(*dns.SVCBMandatory)
					if ok && slices.Contains(mandatory.Code, dns.SVCB_ECHCONFIG) {
						t.Fatal("filtered message has mandatory ECH")
					}
				}
			}
		}
	})
}

func packFuzzMessage(message *dns.Msg) []byte {
	wire, err := message.Pack()
	if err != nil {
		panic(err)
	}

	return wire
}

func svcbValues(record dns.RR) []dns.SVCBKeyValue {
	switch typed := record.(type) {
	case *dns.HTTPS:
		return typed.Value
	case *dns.SVCB:
		return typed.Value
	default:
		return nil
	}
}
