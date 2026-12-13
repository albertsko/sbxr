package policy

import (
	"context"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"

	"github.com/albertsko/sbxr/internal/host/config"
)

type resolverFunc func(string, []byte) ([]byte, error)

const (
	listMode   = "allowlist"
	nameMode   = "hostnames"
	hostRoute  = "host"
	autoRoute  = "auto"
	quad9Route = "quad9"
)

func (f resolverFunc) Resolve(_ context.Context, route string, packet []byte) ([]byte, error) {
	return f(route, packet)
}

func pack(t *testing.T, msg *dns.Msg) []byte {
	t.Helper()

	packet, err := msg.Pack()
	if err != nil {
		t.Fatal(err)
	}

	return packet
}

func reply(t *testing.T, packet []byte, records ...string) *dns.Msg {
	t.Helper()

	query, err := unpack(packet)
	if err != nil {
		t.Fatal(err)
	}

	msg := new(dns.Msg).SetReply(query)

	for _, line := range records {
		rr, err := dns.NewRR(line)
		if err != nil {
			t.Fatal(err)
		}

		msg.Answer = append(msg.Answer, rr)
	}

	return msg
}

func lookup(t *testing.T, p *Policy, name string, kind uint16) int {
	t.Helper()

	packet := pack(t, new(dns.Msg).SetQuestion(name, kind))

	response, err := p.DNS(t.Context(), packet)
	if err != nil {
		t.Fatal(err)
	}

	msg, err := unpack(response)
	if err != nil {
		t.Fatal(err)
	}

	return msg.Rcode
}

func TestAuthorization(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		egress, mode, name, want string
	}{
		{"none", hostRoute, "app.example.", ""},
		{listMode, autoRoute, "APP.example.", hostRoute},
		{listMode, autoRoute, "alias.example.", ""},
		{listMode, hostRoute, "sub.app.example.", ""},
		{nameMode, quad9Route, "example.", hostRoute},
		{nameMode, quad9Route, "notexample.", quad9Route},
		{nameMode, "cloudflare", "a.b.EXAMPLE.", hostRoute},
		{unrestricted, autoRoute, "other.test.", autoRoute},
		{unrestricted, hostRoute, "other.test.", hostRoute},
	} {
		s := config.Defaults(false)
		s.Egress, s.DNS = tc.egress, tc.mode
		s.AllowedDomains = []string{"App.Example"}
		s.PrivateDomains = []string{"Example"}

		var got string

		p := New(s, resolverFunc(func(route string, packet []byte) ([]byte, error) {
			got = route

			return pack(t, reply(t, packet)), nil
		}))

		rcode := lookup(t, p, tc.name, dns.TypeA)
		if got != tc.want || (rcode == dns.RcodeRefused) != (tc.want == "") {
			t.Errorf("%+v: route %q, rcode %d", tc, got, rcode)
		}
	}
}

func TestEmptyAllowlist(t *testing.T) {
	t.Parallel()

	s := config.Defaults(false)
	s.Egress = listMode
	s.PrivateDomains = []string{"example"}
	p := New(s, nil)

	if lookup(t, p, "app.example.", dns.TypeA) != dns.RcodeRefused {
		t.Fatal("private domain bypassed empty allowlist")
	}
}

func TestGrantLifetime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := config.Defaults(false)
		s.Egress = listMode
		s.AllowedDomains = []string{"app.example"}
		p := New(s, resolverFunc(func(_ string, packet []byte) ([]byte, error) {
			return pack(t, reply(t, packet,
				"end. 60 IN A 192.0.2.1",
				"end. 2 IN A 192.0.2.2",
				"end. 0 IN A 192.0.2.3",
				"other. 60 IN A 192.0.2.4",
				"end. 60 IN AAAA 2001:db8::1",
				"alias. 5 IN CNAME end.",
				"APP.example. 9 IN CNAME Alias.")), nil
		}))

		first := netip.MustParseAddr("192.0.2.1")
		second := netip.MustParseAddr("192.0.2.2")

		lookup(t, p, "app.example.", dns.TypeA)

		if !p.Allow(first) || !p.Allow(second) || New(s, nil).Allow(first) {
			t.Fatal("terminal grants missing or shared with another VM")
		}

		for _, ip := range []string{"192.0.2.3", "192.0.2.4", "2001:db8::1"} {
			if p.Allow(netip.MustParseAddr(ip)) {
				t.Errorf("unexpected grant for %s", ip)
			}
		}

		if lookup(t, p, "alias.", dns.TypeA) != dns.RcodeRefused {
			t.Fatal("alias authorized independently")
		}

		time.Sleep(2 * time.Second)

		if !p.Allow(first) || p.Allow(second) {
			t.Fatal("wrong address TTL")
		}

		time.Sleep(3 * time.Second)

		if p.Allow(first) {
			t.Fatal("grant outlived alias")
		}
	})
}

func TestGrantedRequiresOriginalName(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := config.Defaults(false)
		s.Egress = unrestricted
		ip := netip.MustParseAddr("192.0.2.1")
		p := New(s, resolverFunc(func(_ string, packet []byte) ([]byte, error) {
			return pack(t, reply(t, packet,
				"app.example. 2 IN CNAME end.",
				"other.example. 5 IN CNAME end.",
				"end. 10 IN A 192.0.2.1")), nil
		}))

		if !p.Allow(ip) || p.Granted("app.example", ip) {
			t.Fatal("direct IP egress must not grant a name")
		}

		lookup(t, p, "APP.example.", dns.TypeA)

		if !p.Granted("app.example", ip) || p.Granted("end", ip) || p.Granted("other.example", ip) ||
			p.Granted("app.example", netip.MustParseAddr("192.0.2.2")) {
			t.Fatal("grant does not match the original name and address")
		}

		lookup(t, p, "other.example.", dns.TypeA)
		time.Sleep(2 * time.Second)

		if p.Granted("app.example", ip) || !p.Granted("other.example", ip) {
			t.Fatal("shared IP changed another name's grant lifetime")
		}

		p.Invalidate()

		if p.Granted("other.example", ip) || !p.Allow(ip) {
			t.Fatal("invalidation should revoke only the DNS grant")
		}
	})
}

func TestInvalidation(t *testing.T) {
	t.Parallel()

	var p *Policy

	ip := netip.MustParseAddr("2001:db8::1")
	p = New(config.Defaults(false), resolverFunc(func(_ string, packet []byte) ([]byte, error) {
		if p.Allow(ip) {
			p.Invalidate()
		}

		return pack(t, reply(t, packet, "app. 60 IN AAAA 2001:db8::1")), nil
	}))
	lookup(t, p, "app.", dns.TypeAAAA)

	if !p.Allow(ip) {
		t.Fatal("missing IPv6 grant")
	}

	lookup(t, p, "app.", dns.TypeAAAA)

	if p.Allow(ip) {
		t.Fatal("stale response restored grant after invalidation")
	}
}

func TestInvalidAnswers(t *testing.T) {
	t.Parallel()

	for name, modify := range map[string]func(*dns.Msg){
		"zero alias TTL": func(m *dns.Msg) { m.Answer[0].Header().Ttl = 0 },
		"truncated":      func(m *dns.Msg) { m.Truncated = true },
		"negative":       func(m *dns.Msg) { m.Rcode = dns.RcodeNameError },
		"id":             func(m *dns.Msg) { m.Id++ },
		"question":       func(m *dns.Msg) { m.Question[0].Name = "end." },
		"additional":     func(m *dns.Msg) { m.Extra, m.Answer = m.Answer, nil },
		"loop":           func(m *dns.Msg) { m.Answer[0].(*dns.CNAME).Target = "app." },
		"conflict": func(m *dns.Msg) {
			rr, _ := dns.NewRR("app. 10 IN CNAME other.")
			m.Answer = append(m.Answer, rr)
		},
		"address and alias": func(m *dns.Msg) {
			rr, _ := dns.NewRR("app. 10 IN A 192.0.2.1")
			m.Answer = append(m.Answer, rr)
		},
	} {
		p := New(config.Defaults(false), resolverFunc(func(_ string, packet []byte) ([]byte, error) {
			m := reply(t, packet, "app. 60 IN CNAME end.", "end. 60 IN A 192.0.2.1")
			modify(m)

			return pack(t, m), nil
		}))

		_, _ = p.DNS(t.Context(), pack(t, new(dns.Msg).SetQuestion("app.", dns.TypeA)))
		if p.Allow(netip.MustParseAddr("192.0.2.1")) {
			t.Errorf("granted from %s", name)
		}
	}
}

func TestAllExclusions(t *testing.T) {
	t.Parallel()

	s := config.Defaults(false)
	s.Egress = unrestricted
	p := New(s, nil)

	for _, ip := range []string{
		"127.0.0.2", "::1", "::ffff:127.0.0.1", "0.0.0.0", "::", "fe80::1",
		"192.168.127.1", "169.254.169.254", "100.100.100.200", "fd00:ec2::254", "fd20:ce::254",
	} {
		if p.Allow(netip.MustParseAddr(ip)) {
			t.Errorf("allowed %s", ip)
		}
	}

	if !p.Allow(netip.MustParseAddr("192.168.1.1")) {
		t.Fatal("blocked direct connection")
	}
}
