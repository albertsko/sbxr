package network

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

const nameGrantMode = "hostnames"

func wantNameGrant(t *testing.T, g *gate, host string, ip netip.Addr, now time.Time, want bool) {
	t.Helper()

	if got := g.allowsName(host, ip, now); got != want {
		t.Errorf("allowsName(%q, %s, %s) = %v, want %v", host, ip, now, got, want)
	}
}

func TestCredentialNameGrants(t *testing.T) {
	t.Parallel()

	wall := time.Unix(1700000000, 0)
	ip := netip.MustParseAddr(testIPv4)

	for _, mode := range []string{nameGrantMode, allMode, noneMode} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			g := newGate(mode, "api.example", "other.example", "key.example")
			wantNameGrant(t, g, "api.example", ip, wall, false)
			g.remember(grantAnswer(t, "API.example.", dns.TypeA,
				"api.example. 0 IN CNAME alias-target.example.",
				"alias-target.example. 7200 IN A 192.0.2.1"), wall)
			wantNameGrant(t, g, "api.example", ip, wall.Add(59*time.Second), mode != noneMode)
			wantNameGrant(t, g, "API.EXAMPLE.", ip, wall, mode != noneMode)
			g.remember(grantAnswer(t, "key.example.", dns.TypeA, "key.example. 60 IN A 192.0.2.1"), wall)
			wantNameGrant(t, g, "KEY.EXAMPLE.", ip, wall, mode != noneMode)
			wantNameGrant(t, g, "Key.example", ip, wall, false)
			wantNameGrant(t, g, "other.example", ip, wall, false)
			wantNameGrant(t, g, "api.example", ip, wall.Add(60*time.Second), false)
			wantNameGrant(t, g, "alias-target.example", ip, wall, false)
			wantNameGrant(
				t,
				newGate(mode, "api.example", "other.example", "key.example"),
				"api.example",
				ip,
				wall,
				false,
			)

			g.dnsPending = true
			wantNameGrant(t, g, "api.example", ip, wall, false)
			g.dnsPending = false
			service := &dnsService{gate: g}
			service.publish(dnsSnapshot{Search: []string{"new.example"}})
			wantNameGrant(t, g, "api.example", ip, wall, false)
			g.remember(grantAnswer(t, "api.example.", dns.TypeA, "api.example. 60 IN A 192.0.2.1"), wall)
			service.invalidateDiscovery()
			wantNameGrant(t, g, "api.example", ip, wall, false)
		})
	}

	t.Run("independent renewal and sweep", func(t *testing.T) {
		t.Parallel()

		g := newGate(nameGrantMode, "api.example", "other.example", "key.example")
		g.remember(grantAnswer(t, "api.example.", dns.TypeA, "api.example. 60 IN A 192.0.2.1"), wall)
		g.remember(grantAnswer(t, "other.example.", dns.TypeA, "other.example. 7200 IN A 192.0.2.1"), wall)
		g.remember(
			grantAnswer(t, "api.example.", dns.TypeA, "api.example. 60 IN A 192.0.2.1"),
			wall.Add(30*time.Second),
		)
		wantNameGrant(t, g, "api.example", ip, wall.Add(89*time.Second), true)
		wantNameGrant(t, g, "api.example", ip, wall.Add(90*time.Second), false)
		wantNameGrant(t, g, "other.example", ip, wall.Add(3599*time.Second), true)
		wantNameGrant(t, g, "other.example", ip, wall.Add(3600*time.Second), false)
		g.remember(
			grantAnswer(t, "other.example.", dns.TypeA, "other.example. 60 IN A 192.0.2.1"),
			wall.Add(90*time.Second),
		)
		wantNameGrant(t, g, "other.example", ip, wall.Add(3599*time.Second), true)

		if len(g.names) != 1 {
			t.Errorf("stored %d names, want 1", len(g.names))
		}
	})
	t.Run("dual stack", func(t *testing.T) {
		t.Parallel()

		g := newGate(nameGrantMode, "api.example", "other.example", "key.example")
		g.remember(grantAnswer(t, "api.example.", dns.TypeAAAA,
			"api.example. 90 IN AAAA 2001:db8::1", "api.example. 60 IN AAAA ::ffff:192.0.2.1"), wall)

		for _, address := range []string{testIPv4, "::ffff:192.0.2.1", "2001:db8::1"} {
			wantNameGrant(t, g, "api.example", netip.MustParseAddr(address), wall.Add(59*time.Second), true)
		}

		wantNameGrant(t, g, "api.example", ip, wall.Add(60*time.Second), false)
		wantNameGrant(t, g, "api.example", netip.MustParseAddr("2001:db8::1"), wall.Add(90*time.Second), false)
	})
	t.Run("decoded labels", func(t *testing.T) {
		t.Parallel()

		g := newGate(nameGrantMode, "api.example", "other.example", "key.example")
		g.remember(grantAnswer(t, `\065PI.example.`, dns.TypeA, "api.example. 60 IN A 192.0.2.1"), wall)
		wantNameGrant(t, g, "api.example", ip, wall, true)
		g = newGate(nameGrantMode, "api.example", "other.example", "key.example")
		g.remember(grantAnswer(t, `api\.example.`, dns.TypeA, `api\.example. 60 IN A 192.0.2.1`), wall)
		wantNameGrant(t, g, "api.example", ip, wall, false)
	})
	t.Run("excluded addresses", func(t *testing.T) {
		t.Parallel()

		g := newGate(allMode, "api.example", "other.example", "key.example")

		for _, address := range []string{
			publishLoopback4, publishLoopback6, "::ffff:127.0.0.1", wildcardIPv4, "::", "169.254.169.254",
			"fe80::1", "ff02::1", "fd00:ec2::254", "100.100.100.200",
			"10.200.0.1", "fd00:5b58::1", "::ffff:192.0.2.1%en0",
		} {
			addr := netip.MustParseAddr(address)
			g.names[nameGrant{host: "api.example", ip: addr.Unmap()}] = wall.Add(time.Hour)
			wantNameGrant(t, g, "api.example", addr, wall, false)
		}

		wantNameGrant(t, g, "api.example", netip.Addr{}, wall, false)
	})
}

func TestCredentialNameRejectsUnrelatedRecords(t *testing.T) {
	t.Parallel()

	wall := time.Now()

	for _, records := range [][]string{
		{"api.example. 60 IN CNAME .", "api.example. 60 IN A 192.0.2.1"},
		{"api.example. 60 IN CNAME loop.example.", "loop.example. 60 IN CNAME api.example."},
		{
			"api.example. 60 IN CNAME one.example.", "api.example. 60 IN CNAME two.example.",
			"one.example. 60 IN A 192.0.2.1",
		},
		{"unrelated.example. 60 IN A 192.0.2.1"},
	} {
		g := newGate(allMode, "api.example", "other.example", "key.example")
		answer := grantAnswer(t, "api.example.", dns.TypeA, records...)
		answer.Extra = grantAnswer(t, "api.example.", dns.TypeA, "api.example. 60 IN A 192.0.2.1").Answer
		g.remember(answer, wall)
		wantNameGrant(t, g, "api.example", netip.MustParseAddr(testIPv4), wall, false)
	}
}

func TestCredentialNameRejectsUnpackableNames(t *testing.T) {
	t.Parallel()

	// Three 63-byte labels and one 62-byte label need 256 wire bytes including the root.
	oversized := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 62) + "."
	if _, valid := dns.IsDomainName(oversized); !valid {
		t.Fatal("fixture must pass the initial DNS name check")
	}

	for _, kind := range []string{"CNAME target", "question and owner", "unrelated owner"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			answer := grantAnswer(t, "api.example.", dns.TypeA, "api.example. 60 IN A 192.0.2.1")

			switch kind {
			case "CNAME target":
				answer.Answer = append(answer.Answer, &dns.CNAME{
					Hdr:    dns.RR_Header{Name: "api.example.", Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 60},
					Target: oversized,
				})
			case "question and owner":
				answer.Question[0].Name = oversized
				answer.Answer[0].Header().Name = oversized
			case "unrelated owner":
				answer.Answer[0].Header().Name = oversized
			}

			wall := time.Now()
			g := newGate(nameGrantMode, "api.example", "other.example", "key.example")
			g.remember(answer, wall)
			wantNameGrant(t, g, "api.example", netip.MustParseAddr(testIPv4), wall, false)
			wantAllowed(t, g, testIPv4, wall, false)
		})
	}
}
