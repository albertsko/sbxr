package dnsconfig

import (
	"bufio"
	"bytes"
	"fmt"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	firstTestDomain  = "first.test"
	privateDomain    = "private.test"
	secondTestDomain = "second.test"
)

func TestReadMatchesScutilDefaultResolver(t *testing.T) {
	t.Parallel()

	config, err := Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), "/usr/sbin/scutil", "--dns")

	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("scutil --dns: %v\n%s", err, output)
	}

	want, err := scutilDefaultServers(output)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(config.Default, want) {
		t.Errorf("SCDynamicStore default servers = %v, scutil defaults = %v", config.Default, want)
	}
}

func TestServersForUsesLongestScopedResolver(t *testing.T) {
	t.Parallel()

	defaultServer := netip.MustParseAddrPort("192.0.2.1:53")
	vpnServer := netip.MustParseAddrPort("192.0.2.2:53")
	specificServer := netip.MustParseAddrPort("192.0.2.3:53")
	config := Config{
		Default: []netip.AddrPort{defaultServer},
		Scoped: []Scope{
			{
				Domains: []string{"internal.test"},
				Servers: []netip.AddrPort{vpnServer},
				Order:   100,
			},
			{
				Domains: []string{"dev.internal.test"},
				Servers: []netip.AddrPort{specificServer},
				Order:   100,
			},
		},
	}

	want := []netip.AddrPort{specificServer}
	if got := config.ServersFor("api.dev.internal.test"); !slices.Equal(got, want) {
		t.Errorf("ServersFor() = %v, want %v", got, want)
	}
}

func TestServersForUsesLowestSearchOrderForEqualScope(t *testing.T) {
	t.Parallel()

	firstServer := netip.MustParseAddrPort("192.0.2.1:53")
	preferredServer := netip.MustParseAddrPort("192.0.2.2:53")
	config := Config{
		Default: nil,
		Scoped: []Scope{
			{
				Domains: []string{privateDomain},
				Servers: []netip.AddrPort{firstServer},
				Order:   100,
			},
			{
				Domains: []string{privateDomain},
				Servers: []netip.AddrPort{preferredServer},
				Order:   50,
			},
		},
	}

	if got := config.ServersFor("host." + privateDomain); !slices.Equal(
		got,
		[]netip.AddrPort{preferredServer},
	) {
		t.Errorf("ServersFor() = %v, want %v", got, preferredServer)
	}
}

func TestMakeScopesUsesPerDomainSupplementalOrder(t *testing.T) {
	t.Parallel()

	server := netip.MustParseAddrPort("192.0.2.1:53")

	scopes, err := makeScopes(
		[]string{firstTestDomain, "SECOND.TEST."},
		[]int32{200, 100},
		300,
		[]netip.AddrPort{server},
	)
	if err != nil {
		t.Fatal(err)
	}

	want := []Scope{
		{
			Domains: []string{firstTestDomain},
			Servers: []netip.AddrPort{server},
			Order:   200,
		},
		{
			Domains: []string{secondTestDomain},
			Servers: []netip.AddrPort{server},
			Order:   100,
		},
	}
	if !slices.EqualFunc(scopes, want, func(left, right Scope) bool {
		return slices.Equal(left.Domains, right.Domains) &&
			slices.Equal(left.Servers, right.Servers) &&
			left.Order == right.Order
	}) {
		t.Errorf("makeScopes() = %+v, want %+v", scopes, want)
	}
}

func TestMakeScopesRejectsInvalidSupplementalOrders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		orders []int32
	}{
		{name: "length mismatch", orders: []int32{100}},
		{name: "negative order", orders: []int32{100, -1}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := makeScopes(
				[]string{firstTestDomain, secondTestDomain},
				test.orders,
				300,
				nil,
			)
			if err == nil {
				t.Fatal("makeScopes() succeeded, want an error")
			}
		})
	}
}

func TestConfigsEqualIncludesScopedResolvers(t *testing.T) {
	t.Parallel()

	defaultServer := netip.MustParseAddrPort("192.0.2.1:53")
	scopedServer := netip.MustParseAddrPort("192.0.2.2:53")
	left := Config{
		Default: []netip.AddrPort{defaultServer},
		Scoped: []Scope{{
			Domains: []string{privateDomain},
			Servers: []netip.AddrPort{scopedServer},
			Order:   100,
		}},
	}
	right := Config{
		Default: []netip.AddrPort{defaultServer},
		Scoped: []Scope{{
			Domains: []string{privateDomain},
			Servers: []netip.AddrPort{scopedServer},
			Order:   100,
		}},
	}

	if !configsEqual(left, right) {
		t.Fatal("identical scoped configurations compare unequal")
	}

	right.Scoped[0].Domains[0] = "other.test"

	if configsEqual(left, right) {
		t.Fatal("scoped domain change compares equal")
	}
}

func scutilDefaultServers(output []byte) ([]netip.AddrPort, error) {
	type resolver struct {
		domain  bool
		port    uint16
		servers []netip.Addr
	}

	var (
		resolvers []resolver
		current   *resolver
	)

	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "DNS configuration (for scoped queries)" {
			break
		}

		if strings.HasPrefix(line, "resolver #") {
			resolvers = append(resolvers, resolver{port: dnsPort})
			current = &resolvers[len(resolvers)-1]

			continue
		}

		if current == nil {
			continue
		}

		if strings.HasPrefix(line, "domain") && !strings.HasPrefix(line, "search domain") {
			current.domain = true
			continue
		}

		if strings.HasPrefix(line, "port") {
			value, ok := scutilValue(line)
			if !ok {
				return nil, fmt.Errorf("parse scutil port line %q", line)
			}

			port, err := strconv.ParseUint(value, 10, 16)
			if err != nil {
				return nil, fmt.Errorf("parse scutil DNS port %q: %w", value, err)
			}

			current.port = uint16(port)

			continue
		}

		if !strings.HasPrefix(line, "nameserver[") {
			continue
		}

		value, ok := scutilValue(line)
		if !ok {
			return nil, fmt.Errorf("parse scutil nameserver line %q", line)
		}

		addr, err := netip.ParseAddr(value)
		if err != nil {
			return nil, fmt.Errorf("parse scutil nameserver %q: %w", value, err)
		}

		current.servers = append(current.servers, addr)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan scutil output: %w", err)
	}

	for _, resolver := range resolvers {
		if resolver.domain || len(resolver.servers) == 0 {
			continue
		}

		servers := make([]netip.AddrPort, 0, len(resolver.servers))
		for _, addr := range resolver.servers {
			servers = append(servers, netip.AddrPortFrom(addr.Unmap(), resolver.port))
		}

		return servers, nil
	}

	return nil, fmt.Errorf("scutil output has no default resolver:\n%s", output)
}

func scutilValue(line string) (string, bool) {
	_, value, ok := strings.Cut(line, ":")
	return strings.TrimSpace(value), ok
}
