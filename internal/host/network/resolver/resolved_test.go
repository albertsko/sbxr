package resolver

import (
	"context"
	"testing"

	"github.com/miekg/dns"
)

const (
	noDomains  = "Global:"
	publicName = "www.example.org."
)

func TestResolvedRoutes(t *testing.T) {
	t.Parallel()

	const (
		servers = "Global:\nLink 2 (eth0): 192.0.2.1\n"
		device  = "device"
	)

	for _, tc := range []struct {
		name, domains, kind, query string
		host                       bool
	}{
		{"empty search", "Global:\nLink 2 (eth0):", device, publicName, false},
		{"search", noDomains, device, "repo.office.example.", true},
		{"link search", "Global:\nLink 2 (eth0): dev.example", device, "repo.dev.example.", true},
		{"route only", "Global:\nLink 3 (work): ~corp.example", device, "git.corp.example.", true},
		{"label boundary", "Global: ~corp.example", device, "notcorp.example.", false},
		{"root route", "Global:\nLink 3 (work): ~.", device, publicName, true},
		{"renamed WireGuard", noDomains, "wireguard", publicName, true},
		{"renamed TUN", noDomains, "tuntap", publicName, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			table, err := resolvConf(&dns.ClientConfig{
				Servers: []string{"127.0.0.53"},
				Search:  []string{".", "office.example"},
			})
			if err != nil {
				t.Fatal(err)
			}

			if err := table.resolvedDomains(tc.domains, servers); err != nil {
				t.Fatal(err)
			}

			table.iface, table.vpn = "work", vpnLink(tc.kind)
			if addr, local := table.selectServer(tc.query); addr != "127.0.0.53:53" || local != tc.host {
				t.Fatalf("server=%s host=%t", addr, local)
			}
		})
	}
}

func TestResolvedChangesAndFailure(t *testing.T) {
	t.Parallel()

	changes := 0
	r := New(func() { changes++ })
	server, domains, upstream := "127.0.0.53", noDomains, "Global: 192.0.2.1"
	r.discover = func(context.Context) (routes, error) {
		table, err := resolvConf(&dns.ClientConfig{Servers: []string{server}})
		if err != nil {
			return table, err
		}

		err = table.resolvedDomains(domains, upstream)

		return table, err
	}
	check := func(wantChanges int, failed bool) {
		t.Helper()

		table, err := r.snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		addr, local := table.selectServer(publicName)
		if changes != wantChanges || addr != server+":53" || table.failed != failed || local != failed {
			t.Fatalf("changes=%d server=%s failed=%t host=%t", changes, addr, table.failed, local)
		}
	}
	check(0, false)

	upstream = "Global: 192.0.2.2"

	check(1, false)

	domains = "Global:\nmalformed"

	check(2, true)

	domains = ""

	check(3, true)

	server = "192.0.2.3"

	check(4, true)
}
