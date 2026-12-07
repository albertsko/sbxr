package network

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"

	"github.com/albertsko/sbxr/internal/vm"
)

type dnsScope struct {
	Domains []string
	Servers []netip.AddrPort
	IfIndex int
	Order   int32
}

type dnsSnapshot struct {
	Default    dnsScope
	Split      []dnsScope
	Search     []string
	VPNDefault bool
	ReadErr    error
}

type dnsRoute struct {
	Public bool
	Host   dnsScope
}

func chooseRoute(cfg vm.DNS, state dnsSnapshot, name string) dnsRoute {
	name = strings.ToLower(dns.Fqdn(name))
	scope, matched := matchedScope(state, name)

	host := dnsRoute{Public: false, Host: scope}
	if state.ReadErr != nil || cfg.Mode == "host" || matchesDomains(name, cfg.PrivateDomains) {
		return host
	}

	if cfg.Mode == "cloudflare" {
		return dnsRoute{Public: true, Host: dnsScope{}}
	}

	if matched || matchesDomains(name, state.Search) || dns.CountLabel(name) <= 1 ||
		matchesDomains(name, []string{"local", "home.arpa", "internal", "lan"}) || state.VPNDefault {
		return host
	}

	return dnsRoute{Public: true, Host: dnsScope{}}
}

func matchedScope(state dnsSnapshot, name string) (dnsScope, bool) {
	name = strings.ToLower(dns.Fqdn(name))
	best := state.Default
	length := -1

	for _, scope := range state.Split {
		for _, domain := range scope.Domains {
			domain = strings.ToLower(dns.Fqdn(domain))
			if !dns.IsSubDomain(domain, name) {
				continue
			}

			labels := dns.CountLabel(domain)
			if labels > length || (labels == length && scope.Order < best.Order) {
				best = scope
				length = labels
			}
		}
	}

	return best, length >= 0
}

func matchesDomains(name string, domains []string) bool {
	for _, domain := range domains {
		if domain != "" && domain != "." && dns.IsSubDomain(strings.ToLower(dns.Fqdn(domain)), name) {
			return true
		}
	}

	return false
}

func exchangeHost(ctx context.Context, scope dnsScope, q *dns.Msg) (*dns.Msg, error) {
	if q == nil || len(q.Question) == 0 {
		return nil, fmt.Errorf("missing DNS question")
	}

	if len(scope.Servers) == 0 || !scope.Servers[0].IsValid() || scope.Servers[0].Port() == 0 {
		return nil, fmt.Errorf("missing host DNS endpoint")
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	endpoint := scope.Servers[0].String()
	client := &dns.Client{}
	client.Net = "udp"
	client.Timeout = 5 * time.Second

	answer, _, err := client.ExchangeContext(ctx, q, endpoint)
	if err != nil {
		return nil, fmt.Errorf("exchange host DNS UDP: %w", err)
	}

	if err := validateReply(q, answer); err != nil {
		return nil, err
	}

	if !answer.Truncated {
		return answer, nil
	}

	client.Net = "tcp"

	answer, _, err = client.ExchangeContext(ctx, q, endpoint)
	if err != nil {
		return nil, fmt.Errorf("exchange host DNS TCP: %w", err)
	}

	if err := validateReply(q, answer); err != nil {
		return nil, err
	}

	if answer.Truncated {
		return nil, fmt.Errorf("truncated host DNS TCP reply")
	}

	return answer, nil
}
