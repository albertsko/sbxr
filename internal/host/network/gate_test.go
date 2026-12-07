package network

import (
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
)

const (
	testIPv4   = "192.0.2.1"
	firstAlias = "example.test. 60 IN CNAME one.test."
	allMode    = "all"
	noneMode   = "none"
	udpNetwork = "udp"
)

func grantAnswer(t *testing.T, name string, kind uint16, records ...string) *dns.Msg {
	t.Helper()

	request := new(dns.Msg).SetQuestion(name, kind)
	answer := new(dns.Msg).SetReply(request)

	for _, record := range records {
		rr, err := dns.NewRR(record)
		if err != nil {
			t.Fatal(err)
		}

		answer.Answer = append(answer.Answer, rr)
	}

	wire, err := answer.Pack()
	if err != nil {
		t.Fatal(err)
	}

	result := new(dns.Msg)
	if err := result.Unpack(wire); err != nil {
		t.Fatal(err)
	}

	return result
}

func wantAllowed(t *testing.T, g *gate, addr string, now time.Time, want bool) {
	t.Helper()

	if got := g.allows(netip.MustParseAddr(addr), now); got != want {
		t.Fatalf("allows(%s, %s) = %v, want %v", addr, now, got, want)
	}
}

func TestDNSGrantLifetime(t *testing.T) {
	t.Parallel()

	wall := time.Unix(1700000000, 0)

	for _, tc := range []struct {
		name, record string
		expiry       time.Duration
	}{
		{"zero", "example.test. 0 IN A 192.0.2.1", 60 * time.Second},
		{"short", "example.test. 30 IN A 192.0.2.1", 60 * time.Second},
		{"hour", "example.test. 3600 IN A 192.0.2.1", 3600 * time.Second},
		{"long", "example.test. 7200 IN A 192.0.2.1", 3600 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newGate("hostnames")
			g.remember(grantAnswer(t, "example.test.", dns.TypeA, tc.record), wall)
			wantAllowed(t, g, testIPv4, wall.Add(tc.expiry-time.Second), true)
			wantAllowed(t, g, testIPv4, wall.Add(tc.expiry), false)
			wantAllowed(t, g, testIPv4, wall.Add(24*time.Hour), false)
			wantAllowed(t, newGate("hostnames"), testIPv4, wall, false)
		})
	}

	t.Run("renewal and shared address", func(t *testing.T) {
		t.Parallel()

		g := newGate("hostnames")
		g.remember(grantAnswer(t, "example.test.", dns.TypeA, "example.test. 120 IN A 192.0.2.1"), wall)
		g.remember(grantAnswer(t, "other.test.", dns.TypeA, "other.test. 0 IN A 192.0.2.1"), wall.Add(time.Second))
		wantAllowed(t, g, testIPv4, wall.Add(119*time.Second), true)
		g.remember(
			grantAnswer(t, "example.test.", dns.TypeA, "example.test. 120 IN A 192.0.2.1"),
			wall.Add(time.Minute),
		)
		wantAllowed(t, g, testIPv4, wall.Add(179*time.Second), true)
		wantAllowed(t, g, testIPv4, wall.Add(180*time.Second), false)
	})
	t.Run("dual stack and mapped addresses", func(t *testing.T) {
		t.Parallel()

		g := newGate("hostnames")
		g.remember(
			grantAnswer(
				t,
				"example.test.",
				dns.TypeAAAA,
				"example.test. 60 IN AAAA 2001:db8::1",
				"example.test. 60 IN AAAA ::ffff:192.0.2.1",
			),
			wall,
		)
		wantAllowed(t, g, "2001:db8::1", wall.Add(59*time.Second), true)
		wantAllowed(t, g, testIPv4, wall.Add(59*time.Second), true)
		wantAllowed(t, g, "::ffff:192.0.2.1", wall.Add(59*time.Second), true)
		wantAllowed(t, g, "2001:db8::1", wall.Add(60*time.Second), false)
	})
	t.Run("CNAME path minimum", func(t *testing.T) {
		t.Parallel()

		g := newGate("hostnames")
		g.remember(grantAnswer(
			t,
			"EXAMPLE.test.",
			dns.TypeA,
			"last.test. 600 IN A 192.0.2.1",
			"middle.test. 90 IN CNAME last.test.",
			"example.test. 300 IN CNAME middle.test.",
		), wall)
		wantAllowed(t, g, testIPv4, wall.Add(89*time.Second), true)
		wantAllowed(t, g, testIPv4, wall.Add(90*time.Second), false)
	})
}

func TestDNSGrantRejectsInvalidAnswers(t *testing.T) {
	t.Parallel()

	wall := time.Unix(1700000000, 0)

	for _, tc := range []struct {
		name   string
		mutate func(*dns.Msg)
	}{
		{"query", func(m *dns.Msg) { m.Response = false }},
		{"negative", func(m *dns.Msg) { m.Rcode = dns.RcodeNameError }},
		{"truncated", func(m *dns.Msg) { m.Truncated = true }},
		{"opcode", func(m *dns.Msg) { m.Opcode = dns.OpcodeUpdate }},
		{"multiple questions", func(m *dns.Msg) { m.Question = append(m.Question, m.Question[0]) }},
		{"question class", func(m *dns.Msg) { m.Question[0].Qclass = dns.ClassCHAOS }},
		{"question type", func(m *dns.Msg) { m.Question[0].Qtype = dns.TypeTXT }},
		{"answer class", func(m *dns.Msg) { m.Answer[0].Header().Class = dns.ClassCHAOS }},
		{"answer type", func(m *dns.Msg) { m.Question[0].Qtype = dns.TypeAAAA }},
		{"unrelated", func(m *dns.Msg) { m.Answer[0].Header().Name = "unrelated.test." }},
		{"authority", func(m *dns.Msg) { m.Ns = m.Answer; m.Answer = nil }},
		{"additional", func(m *dns.Msg) { m.Extra = m.Answer; m.Answer = nil }},
		{"IPv6 in A", func(m *dns.Msg) { m.Answer[0].(*dns.A).A = net.ParseIP("2001:db8::1") }},
		{"invalid owner", func(m *dns.Msg) {
			m.Question[0].Name = "bad..test."
			m.Answer[0].Header().Name = "bad..test."
		}},
		{"malformed address", func(m *dns.Msg) { m.Answer[0].(*dns.A).A = []byte{192, 0, 2} }},
		{"CNAME class", func(m *dns.Msg) {
			m.Answer[0].Header().Name = "target.test."

			rr, err := dns.NewRR("example.test. 60 CH CNAME target.test.")
			if err != nil {
				t.Fatal(err)
			}

			m.Answer = append(m.Answer, rr)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newGate("hostnames")
			answer := grantAnswer(t, "example.test.", dns.TypeA, "example.test. 60 IN A 192.0.2.1")
			tc.mutate(answer)
			g.remember(answer, wall)
			wantAllowed(t, g, testIPv4, wall, false)
			wantAllowed(t, g, "2001:db8::1", wall, false)
		})
	}
}

func TestGateModes(t *testing.T) {
	t.Parallel()

	wall := time.Now()

	for _, mode := range []string{allMode, noneMode, "hostnames"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			g := newGate(mode)
			for _, addr := range []string{
				"::ffff:192.0.2.1%en0", "127.0.0.1", "::1", "::ffff:127.0.0.1", wildcardIPv4, "::", "169.254.169.254",
				"fe80::1", "ff02::1", "fd00:ec2::254", "100.100.100.200", "10.200.0.1", "fd00:5b58::1",
			} {
				g.grants[netip.MustParseAddr(addr).Unmap()] = wall.Add(time.Hour)
				wantAllowed(t, g, addr, wall, false)
				delete(g.grants, netip.MustParseAddr(addr).Unmap())
			}

			for _, addr := range []string{"192.168.10.1", "fd00:abcd::1", testIPv4} {
				wantAllowed(t, g, addr, wall, mode == allMode)
				g.grants[netip.MustParseAddr(addr)] = wall.Add(time.Hour)
				wantAllowed(t, g, addr, wall, mode != noneMode)
			}
		})
	}
}

func localSocketIP(t *testing.T) string {
	t.Helper()

	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}

	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}

		addresses, err := iface.Addrs()
		if err != nil {
			t.Fatal(err)
		}

		if ip := usableSocketIP(iface.Flags, addresses); ip != "" {
			return ip
		}
	}

	t.Fatal("no non-loopback IPv4 interface for socket fixture")

	return ""
}

func usableSocketIP(flags net.Flags, addresses []net.Addr) string {
	if flags&net.FlagUp == 0 {
		return ""
	}

	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address.String())
		if err == nil && prefix.Addr().Is4() && prefix.Addr().IsGlobalUnicast() && !excludedAddress(prefix.Addr()) {
			return prefix.Addr().String()
		}
	}

	return ""
}

func TestGateDialsReachableSockets(t *testing.T) {
	t.Parallel()

	ip := localSocketIP(t)
	for _, protocol := range []string{"tcp", udpNetwork} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			address := net.JoinHostPort(ip, "0")

			var receive func()

			if protocol == "tcp" {
				listener, err := (&net.ListenConfig{}).Listen(t.Context(), protocol, address)
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()

				address = listener.Addr().String()
				receive = func() {
					peer, err := listener.Accept()
					if err != nil {
						t.Fatal(err)
					}
					defer peer.Close()

					if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
						t.Fatal(err)
					}

					buf := make([]byte, 1)
					if _, err := peer.Read(buf); err != nil {
						t.Fatal(err)
					}

					if string(buf) != "x" {
						t.Fatalf("received %q", buf)
					}
				}
			} else {
				listener, err := (&net.ListenConfig{}).ListenPacket(t.Context(), protocol, address)
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()

				address = listener.LocalAddr().String()
				receive = func() {
					if err := listener.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
						t.Fatal(err)
					}

					buf := make([]byte, 1)
					if _, _, err := listener.ReadFrom(buf); err != nil {
						t.Fatal(err)
					}

					if string(buf) != "x" {
						t.Fatalf("received %q", buf)
					}
				}
			}

			for _, mode := range []string{allMode, "hostnames", noneMode} {
				g := newGate(mode)
				if mode != allMode {
					conn, err := g.DialContext(t.Context(), protocol, address)
					if conn != nil {
						conn.Close()
					}

					if err == nil || !strings.Contains(err.Error(), "excluded") {
						t.Fatalf("%s ungranted dial = %v", mode, err)
					}
				}

				if mode != allMode {
					g.remember(grantAnswer(t, "socket.test.", dns.TypeA, "socket.test. 60 IN A "+ip), time.Now())
				}

				conn, err := g.DialContext(t.Context(), protocol, address)
				if mode == noneMode {
					if conn != nil {
						conn.Close()
					}

					if err == nil {
						t.Fatal("none mode allowed granted dial")
					}

					continue
				}

				if err != nil {
					t.Fatal(err)
				}

				if _, err := conn.Write([]byte("x")); err != nil {
					conn.Close()
					t.Fatal(err)
				}

				receive()
				conn.Close()
			}
		})
	}
}

func TestGateConcurrentGrants(t *testing.T) {
	t.Parallel()

	g := newGate("hostnames")
	answer := grantAnswer(t, "example.test.", dns.TypeA, "example.test. 60 IN A 192.0.2.1")
	wall := time.Now()

	results := make(chan bool, 20)

	var workers sync.WaitGroup
	for range 20 {
		workers.Go(func() {
			allowed := true

			for range 100 {
				g.remember(answer, wall)

				if !g.allows(netip.MustParseAddr(testIPv4), wall) {
					allowed = false
				}
			}

			results <- allowed
		})
	}

	workers.Wait()
	close(results)

	for allowed := range results {
		if !allowed {
			t.Error("concurrent grant was denied")
		}
	}
}

func TestGateSweepsExpiredGrants(t *testing.T) {
	t.Parallel()

	g := newGate("hostnames")
	wall := time.Now()
	g.remember(grantAnswer(t, "one.test.", dns.TypeA, "one.test. 60 IN A 192.0.2.1"), wall)
	g.remember(grantAnswer(t, "two.test.", dns.TypeA, "two.test. 60 IN A 192.0.2.2"), wall.Add(time.Minute))

	if len(g.grants) != 1 {
		t.Fatalf("stored %d grants, want 1", len(g.grants))
	}

	for _, expiry := range g.grants {
		if expiry != expiry.Round(0) {
			t.Fatal("grant retained monotonic clock")
		}
	}
}

func TestDNSGrantRejectsWrongAddressFamily(t *testing.T) {
	t.Parallel()

	g := newGate("hostnames")
	answer := grantAnswer(t, "example.test.", dns.TypeAAAA, "example.test. 60 IN AAAA 2001:db8::1")
	answer.Answer[0].(*dns.AAAA).AAAA = net.IP{192, 0, 2, 1}
	wall := time.Now()
	g.remember(answer, wall)
	wantAllowed(t, g, testIPv4, wall, false)
}

func TestDNSGrantRejectsMalformedCNAMEChains(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		records []string
	}{
		{"conflicting targets", []string{
			firstAlias, "example.test. 60 IN CNAME two.test.",
			"one.test. 60 IN A 192.0.2.1", "two.test. 60 IN A 192.0.2.2",
		}},
		{"address at alias", []string{
			firstAlias, "example.test. 60 IN A 192.0.2.1",
			"one.test. 60 IN A 192.0.2.2",
		}},
		{"cycle", []string{
			firstAlias, "one.test. 60 IN CNAME example.test.",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newGate("hostnames")
			wall := time.Now()
			answer := grantAnswer(t, "example.test.", dns.TypeA, tc.records...)
			done := make(chan struct{})

			go func() { g.remember(answer, wall); close(done) }()

			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("CNAME traversal did not finish")
			}

			for _, address := range []string{testIPv4, "192.0.2.2"} {
				if g.allows(netip.MustParseAddr(address), wall) {
					t.Errorf("malformed chain granted %s", address)
				}
			}
		})
	}
}

func TestSocketFixtureAddressSelection(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		flags         net.Flags
		address, want string
	}{
		{"down", 0, "192.0.2.1/24", ""},
		{"gateway", net.FlagUp, "10.200.0.1/24", ""},
		{"metadata", net.FlagUp, "100.100.100.200/24", ""},
		{"up", net.FlagUp, "192.0.2.1/24", testIPv4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ip, address, err := net.ParseCIDR(tc.address)
			if err != nil {
				t.Fatal(err)
			}

			address.IP = ip
			if got := usableSocketIP(tc.flags, []net.Addr{address}); got != tc.want {
				t.Fatalf("selected %q, want %q", got, tc.want)
			}
		})
	}
}
