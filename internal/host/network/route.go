package network

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/miekg/dns"

	"github.com/albertsko/sbxr/internal/vm"
)

const (
	dnsModeHost       = "host"
	dnsModeCloudflare = "cloudflare"
)

type dnsScope struct {
	Domains []string
	Servers []netip.AddrPort
	IfIndex int
	Order   int32
}

type dnsSnapshot struct {
	SourceIdentity string
	Default        dnsScope
	Split          []dnsScope
	Search         []string
	VPNDefault     bool
	ReadErr        error
}

type dnsRoute struct {
	Public bool
	Host   dnsScope
}

// DefaultRoute returns the policy's route for names outside all domain-specific rules.
func (state dnsSnapshot) DefaultRoute(cfg vm.DNS) dnsRoute {
	public := state.ReadErr == nil && cfg.Mode != dnsModeHost && (cfg.Mode == dnsModeCloudflare || !state.VPNDefault)
	if public {
		return dnsRoute{Public: true, Host: dnsScope{}}
	}

	return dnsRoute{Public: false, Host: state.Default}
}

func chooseRoute(cfg vm.DNS, state dnsSnapshot, name string) dnsRoute {
	name = strings.ToLower(dns.Fqdn(name))
	scope, matched := matchedScope(state, name)

	host := dnsRoute{Public: false, Host: scope}
	if state.ReadErr != nil || cfg.Mode == dnsModeHost || matchesDomains(name, cfg.PrivateDomains) {
		return host
	}

	if cfg.Mode == dnsModeCloudflare {
		return dnsRoute{Public: true, Host: dnsScope{}}
	}

	if matched || matchesDomains(name, state.Search) || dns.CountLabel(name) <= 1 ||
		matchesDomains(name, []string{"local", "home.arpa", "internal", "lan"}) || state.VPNDefault {
		return host
	}

	return state.DefaultRoute(cfg)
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
	client.Dialer = &net.Dialer{}
	bindDNSInterface(client.Dialer, scope.IfIndex)

	answer, err := exchangeHostWire(ctx, client, q, endpoint)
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

	answer, err = exchangeHostWire(ctx, client, q, endpoint)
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

func exchangeHostWire(ctx context.Context, client *dns.Client, q *dns.Msg, endpoint string) (*dns.Msg, error) {
	conn, err := client.DialContext(ctx, endpoint)
	if err != nil {
		return nil, fmt.Errorf("dial host DNS: %w", err)
	}
	defer func() { _ = conn.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, fmt.Errorf("set host DNS deadline: %w", err)
	}

	if err := conn.WriteMsg(q); err != nil {
		return nil, fmt.Errorf("write host DNS query: %w", err)
	}

	conn.UDPSize = 65535

	wire, err := conn.ReadMsgHeader(nil)
	if err != nil {
		return nil, fmt.Errorf("read host DNS reply: %w", err)
	}

	if err := validateDNSWire(wire); err != nil {
		return nil, err
	}

	answer := new(dns.Msg)
	if err := answer.Unpack(wire); err != nil {
		return nil, fmt.Errorf("unpack host DNS reply: %w", err)
	}

	return answer, nil
}

func dnsSourceIdentity(entries []string) string {
	slices.Sort(entries)
	return strings.Join(slices.Compact(entries), "\n")
}
