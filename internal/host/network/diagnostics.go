package network

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
)

const dnsProbeName = "example.com." // A public name that never comes from host discovery.

// DNSState describes DNS routing without resolver addresses, grants or credentials.
type DNSState struct {
	Mode           string   `json:"mode"`
	PublicResolver string   `json:"public_resolver"` // cloudflare, host or unavailable during a refresh.
	VPNDefault     bool     `json:"vpn_default"`
	DiscoveryError string   `json:"discovery_error,omitzero"`
	SplitDomains   []string `json:"split_domains"`
	SearchDomains  []string `json:"search_domains"`
	PrivateDomains []string `json:"private_domains"`
}

// DNSState returns a copy of the routing snapshot that guest queries currently use.
func (r *Runtime) DNSState() DNSState { return r.dns.diagnostics() }

func (s *dnsService) diagnostics() DNSState {
	s.gate.mu.Lock()
	state := cloneDNSState(s.state)
	pending := s.gate.dnsPending
	s.gate.mu.Unlock()

	if pending {
		result := describeDNS(s.config, dnsSnapshot{})
		result.PublicResolver = "unavailable"
		result.DiscoveryError = "DNS refresh pending"

		return result
	}

	result := describeDNS(s.config, state)
	if state.ReadErr != nil {
		result.DiscoveryError = "discovery unavailable"
	}

	return result
}

// ProbeDNS reads the host DNS configuration once and checks DoH with a public name.
func ProbeDNS(ctx context.Context, config vm.DNS) (DNSState, error) {
	client := newDoHClient()
	defer client.CloseIdleConnections()

	return probeDNS(ctx, config, readSysDNS, client)
}

// probeDNS checks DoH reachability even when the current route sends public names to host DNS.
func probeDNS(
	ctx context.Context, config vm.DNS, read func(context.Context) (dnsSnapshot, error), client *http.Client,
) (DNSState, error) {
	state, err := read(ctx)
	if err != nil {
		state = dnsSnapshot{
			SourceIdentity: "",
			Default:        dnsScope{},
			Split:          nil,
			Search:         nil,
			VPNDefault:     false,
			ReadErr:        err,
		}
	}

	result := describeDNS(config, cloneDNSState(state))
	if err != nil {
		result.DiscoveryError = "discovery unavailable: " + err.Error()
	}

	q := new(dns.Msg).SetQuestion(dnsProbeName, dns.TypeA)

	answer, err := exchangeDoH(ctx, client, q)
	if err != nil {
		return result, fmt.Errorf("probe DoH: %w", err)
	}

	if answer.Rcode != dns.RcodeSuccess {
		return result, fmt.Errorf("probe DoH: %s answered %s", dnsProbeName, dns.RcodeToString[answer.Rcode])
	}

	return result, nil
}

func describeDNS(config vm.DNS, state dnsSnapshot) DNSState {
	resolver := "host"
	if chooseRoute(config, state, dnsProbeName).Public {
		resolver = "cloudflare"
	}

	split := []string{}

	if state.ReadErr == nil {
		for _, scope := range state.Split {
			for _, domain := range scope.Domains {
				domain = strings.ToLower(dns.Fqdn(domain))
				if domain != "." {
					split = append(split, domain)
				}
			}
		}
	}

	slices.Sort(split)

	return DNSState{
		Mode:           config.Mode,
		PublicResolver: resolver,
		VPNDefault:     state.VPNDefault,
		DiscoveryError: "",
		SplitDomains:   slices.Compact(split),
		SearchDomains:  append([]string{}, state.Search...),
		PrivateDomains: append([]string{}, config.PrivateDomains...),
	}
}
