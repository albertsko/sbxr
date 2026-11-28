package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync/atomic"

	"github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/albertsko/sbxr/internal/local/config"
)

var errDNSRefused = errors.New("DNS is refused until the Stage 3 resolver is available")

type egressPolicy struct {
	allow []netip.Prefix
	deny  []netip.Prefix
}

type policyDialer struct {
	policy          atomic.Pointer[egressPolicy]
	loopback        map[netip.Addr]struct{}
	publishedByPeer func(port uint16) bool
	dialer          net.Dialer
}

func newPolicyDialer(loopback []netip.Addr, publishedByPeer func(uint16) bool) *policyDialer {
	addresses := make(map[netip.Addr]struct{}, len(loopback))
	for _, address := range loopback {
		addresses[address.Unmap()] = struct{}{}
	}

	return &policyDialer{
		policy:          atomic.Pointer[egressPolicy]{},
		loopback:        addresses,
		publishedByPeer: publishedByPeer,
		dialer:          net.Dialer{},
	}
}

func (d *policyDialer) SetPolicy(effective config.EffectiveHost) error {
	policy, err := compileEgressPolicy(effective)
	if err != nil {
		return err
	}

	d.policy.Store(policy)

	return nil
}

func (d *policyDialer) Close() {
	d.policy.Store(nil)
}

func (d *policyDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if network != "tcp4" && network != "tcp6" && network != "udp4" && network != "udp6" {
		return nil, fmt.Errorf("egress network %q is denied", network)
	}

	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("parse egress destination %q: %w", address, err)
	}

	destination, err := netip.ParseAddr(host)
	if err != nil {
		return nil, fmt.Errorf("egress destination must be an IP address: %q", host)
	}

	destination = destination.Unmap()

	portValue, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || portValue == 0 {
		return nil, fmt.Errorf("egress destination port is invalid: %q", portText)
	}

	port := uint16(portValue)
	if d.fixedDeny(destination, port) {
		return nil, fmt.Errorf("egress to fixed-deny destination %s is denied", netip.AddrPortFrom(destination, port))
	}

	policy := d.policy.Load()
	if policy == nil || !policy.allows(destination) {
		return nil, fmt.Errorf("egress to %s is denied by policy", netip.AddrPortFrom(destination, port))
	}

	conn, err := d.dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, fmt.Errorf("dial allowed egress destination %s: %w", address, err)
	}

	return conn, nil
}

func (d *policyDialer) fixedDeny(address netip.Addr, port uint16) bool {
	if address.IsLoopback() || address.IsUnspecified() {
		return true
	}

	if _, ok := d.loopback[address]; ok {
		return true
	}

	return d.publishedByPeer != nil && d.publishedByPeer(port)
}

func (policy *egressPolicy) allows(address netip.Addr) bool {
	for _, denied := range policy.deny {
		if denied.Contains(address) {
			return false
		}
	}

	for _, allowed := range policy.allow {
		if allowed.Contains(address) {
			return true
		}
	}

	return false
}

func compileEgressPolicy(effective config.EffectiveHost) (*egressPolicy, error) {
	allow, err := ipPrefixes(effective.Egress.Allow)
	if err != nil {
		return nil, fmt.Errorf("compile egress allow rules: %w", err)
	}

	deny, err := ipPrefixes(effective.Egress.Deny)
	if err != nil {
		return nil, fmt.Errorf("compile egress deny rules: %w", err)
	}

	return &egressPolicy{allow: allow, deny: deny}, nil
}

//nolint:unparam // Keep the error result for Stage 3 domain-rule compilation.
func ipPrefixes(rules []config.Attributed[config.EgressRule]) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(rules))
	for _, attributed := range rules {
		rule := string(attributed.Value)

		if address, err := netip.ParseAddr(rule); err == nil {
			bits := 128
			if address.Is4() {
				bits = 32
			}

			prefixes = append(prefixes, netip.PrefixFrom(address.Unmap(), bits))

			continue
		}

		prefix, err := netip.ParsePrefix(rule)
		if err != nil {
			// Domain rules become useful in Stage 3. The refusing resolver keeps
			// them closed during Stage 2, so they do not enter the IP matcher.
			continue
		}

		prefixes = append(prefixes, prefix.Masked())
	}

	return prefixes, nil
}

type refusingResolver struct{}

func (refusingResolver) Resolve(context.Context, stack.DNSQuery) ([]byte, error) {
	return nil, errDNSRefused
}

func physicalLoopbackAddresses() ([]netip.Addr, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list physical-host interfaces: %w", err)
	}

	var addresses []netip.Addr

	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback == 0 {
			continue
		}

		interfaceAddresses, err := iface.Addrs()
		if err != nil {
			return nil, fmt.Errorf("list loopback interface %q addresses: %w", iface.Name, err)
		}

		for _, value := range interfaceAddresses {
			prefix, err := netip.ParsePrefix(value.String())
			if err != nil {
				continue
			}

			addresses = append(addresses, prefix.Addr().Unmap())
		}
	}

	return addresses, nil
}
