// Package egress enforces each host VM's HTTP egress policy on the physical host.
package egress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
)

type credential struct {
	Domain          string `json:"domain"`
	Placeholder     string `json:"placeholder"`
	Environment     string `json:"environment,omitempty"`
	KeychainAccount string `json:"keychain_account,omitempty"`
}

type policy struct {
	Allow       []string     `json:"allow"`
	Deny        []string     `json:"deny"`
	Credentials []credential `json:"credentials"`
}

// Initialize writes the initial policy and the host VM's unique CA.
func Initialize(dir string) error {
	p := policy{
		Allow: []string{
			"registry-1.docker.io", "auth.docker.io", "production.cloudflare.docker.com", "production.cloudfront.docker.com",
			"ghcr.io", "pkg-containers.githubusercontent.com",
			"quay.io", "cdn.quay.io", "cdn01.quay.io", "cdn02.quay.io", "cdn03.quay.io", "cdn04.quay.io", "cdn05.quay.io", "cdn06.quay.io",
			"registry.k8s.io", "cdn.registry.k8s.io", "us-central1-docker.pkg.dev", "europe-west10-docker.pkg.dev",
		},
		Deny:        []string{},
		Credentials: []credential{},
	}

	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return fmt.Errorf("encode policy: %w", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "egress.json"), data, 0o600); err != nil {
		return fmt.Errorf("create policy: %w", err)
	}

	return createAuthority(dir)
}

func domainMatch(rule, name string) bool {
	if suffix, ok := strings.CutPrefix(rule, "*."); ok {
		return suffix != "" && strings.HasSuffix(name, "."+suffix)
	}

	return rule == name
}

func match(rules []string, name string, ip netip.Addr) (bool, bool) {
	var domain, address bool

	for _, rule := range rules {
		if prefix, err := netip.ParsePrefix(rule); err == nil {
			address = address || prefix.Contains(ip)
			continue
		}

		domain = domain || domainMatch(strings.ToLower(rule), name)
	}

	return domain, address
}

func (p policy) resolve(ctx context.Context, name string) (netip.Addr, error) {
	// Check guest-supplied names before exposing them to the physical DNS resolver.
	if _, err := netip.ParseAddr(name); err != nil {
		allowed, _ := match(p.Allow, name, netip.Addr{})

		denied, _ := match(p.Deny, name, netip.Addr{})
		if !validDomain(name) || denied || !allowed {
			return netip.Addr{}, errors.New("DNS destination denied by host policy")
		}
	}

	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("resolve destination: %w", err)
	}

	local, err := net.InterfaceAddrs()
	if err != nil {
		return netip.Addr{}, fmt.Errorf("read host interfaces: %w", err)
	}

	for _, a := range ips {
		ip := a.Unmap()
		if !ip.IsGlobalUnicast() {
			continue
		}

		onHost := false

		for _, iface := range local {
			prefix, err := netip.ParsePrefix(iface.String())
			if err == nil && prefix.Addr().Unmap() == ip {
				onHost = true
				break
			}
		}

		dd, di := match(p.Deny, name, ip)

		ad, ai := match(p.Allow, name, ip)
		if onHost || dd || di || (!ai && (!ad || ip.IsPrivate())) {
			continue
		}

		return ip, nil
	}

	return netip.Addr{}, errors.New("egress denied by host policy")
}
