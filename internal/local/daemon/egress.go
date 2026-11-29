package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/egress/intercept"
	"github.com/albertsko/sbxr/internal/host/egress/policy"
	"github.com/albertsko/sbxr/internal/host/network/flows"
	"github.com/albertsko/sbxr/internal/host/network/link"
	networkstack "github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/logging"
)

const (
	auditKindDNS        = "dns"
	auditKindFlow       = "flow"
	auditKindCredential = "credential"
	auditNameSourceNone = "none"
	auditProtoTCP       = "tcp"
)

type policyState struct {
	current atomic.Pointer[policy.Policy]
}

func newPolicyState(initial *policy.Policy) *policyState {
	state := &policyState{current: atomic.Pointer[policy.Policy]{}}
	state.current.Store(initial)

	return state
}

func (state *policyState) Set(next *policy.Policy) {
	state.current.Store(next)
}

func (state *policyState) DecideName(name string) (bool, string, string) {
	decision := state.current.Load().Name(name)

	return decision.Verdict == policy.VerdictAllow,
		decision.Reason.String(),
		decision.Rule
}

func (state *policyState) DecideAddr(addr netip.Addr) (bool, string, string) {
	decision := state.current.Load().Addr(netip.AddrPortFrom(addr.Unmap(), 0))

	return decision.Verdict == policy.VerdictAllow,
		decision.Reason.String(),
		decision.Rule
}

func (state *policyState) Name(name string) policy.Decision {
	return state.current.Load().Name(name)
}

type numericDialer struct {
	endpoint *link.Endpoint
	dialer   net.Dialer
}

func (dialer *numericDialer) DialContext(
	ctx context.Context,
	network string,
	address string,
) (net.Conn, error) {
	switch network {
	case "tcp4", "tcp6", "udp4", "udp6":
	default:
		return nil, fmt.Errorf("egress network %q is not supported", network)
	}

	destination, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, fmt.Errorf("egress destination must be a numeric IP and port: %w", err)
	}

	if destination.Port() == 0 {
		return nil, errors.New("egress destination port is zero")
	}

	var (
		conn    net.Conn
		dialErr error
	)

	ran := dialer.endpoint.WithActive(func() {
		conn, dialErr = dialer.dialer.DialContext(ctx, network, address)
	})
	if !ran {
		return nil, errors.New("host VM network is not active")
	}

	if dialErr != nil {
		return nil, fmt.Errorf("dial numeric egress destination %s: %w", destination, dialErr)
	}

	return conn, nil
}

type dnsUpstreams struct {
	mu         sync.RWMutex
	override   []netip.AddrPort
	overridden bool
}

func newDNSUpstreams() *dnsUpstreams {
	return &dnsUpstreams{
		mu:         sync.RWMutex{},
		override:   nil,
		overridden: false,
	}
}

func (upstreams *dnsUpstreams) SetOverride(servers []netip.AddrPort, overridden bool) {
	upstreams.mu.Lock()
	upstreams.override = slices.Clone(servers)
	upstreams.overridden = overridden
	upstreams.mu.Unlock()
}

func (upstreams *dnsUpstreams) Servers(
	ctx context.Context,
	name string,
) ([]netip.AddrPort, error) {
	upstreams.mu.RLock()

	if upstreams.overridden {
		servers := slices.Clone(upstreams.override)
		upstreams.mu.RUnlock()

		return servers, nil
	}

	upstreams.mu.RUnlock()

	servers, err := systemDNSServers(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("read physical-host DNS configuration: %w", err)
	}

	return servers, nil
}

func (daemon *Daemon) reloadDNSUpstreams(ctx context.Context) error {
	global, err := config.NewGlobal(daemon.dirs.Config).Load(ctx)
	if err != nil {
		return fmt.Errorf("load global DNS configuration: %w", err)
	}

	if global.Value.DNS == nil {
		daemon.dns.SetOverride(nil, false)

		return nil
	}

	servers := make([]netip.AddrPort, 0, len(global.Value.DNS.Upstreams))
	for _, value := range global.Value.DNS.Upstreams {
		server, err := netip.ParseAddrPort(string(value))
		if err != nil {
			return fmt.Errorf("parse DNS upstream %q: %w", value, err)
		}

		servers = append(servers, server)
	}

	daemon.dns.SetOverride(servers, true)

	return nil
}

func compileHostPolicy(
	effective config.EffectiveHost,
	generation uint64,
	fixedDeny func(netip.AddrPort) bool,
) (*policy.Policy, error) {
	allow := make([]string, 0, len(effective.Egress.Allow))
	for _, attributed := range effective.Egress.Allow {
		allow = append(allow, string(attributed.Value))
	}

	deny := make([]string, 0, len(effective.Egress.Deny))
	for _, attributed := range effective.Egress.Deny {
		deny = append(deny, string(attributed.Value))
	}

	compiled, err := policy.Compile(policy.Options{
		Allow:      allow,
		Deny:       deny,
		FixedDeny:  fixedDeny,
		Generation: generation,
	})
	if err != nil {
		return nil, fmt.Errorf("compile egress policy: %w", err)
	}

	return compiled, nil
}

func (daemon *Daemon) fixedDeny(dst netip.AddrPort) bool {
	address := dst.Addr().Unmap()

	if address.IsLoopback() ||
		address.IsUnspecified() ||
		address == networkstack.GatewayIPv4 ||
		address == networkstack.GatewayIPv6 ||
		slices.Contains(daemon.loopback, address) {
		return true
	}

	return dst.Port() != 0 &&
		daemon.isPublishedPort(dst.Port()) &&
		slices.Contains(daemon.localAddresses, address)
}

func physicalHostAddresses() ([]netip.Addr, []netip.Addr, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, nil, fmt.Errorf("list physical-host interfaces: %w", err)
	}

	var (
		loopback []netip.Addr
		local    []netip.Addr
	)

	for _, iface := range interfaces {
		addresses, err := iface.Addrs()
		if err != nil {
			return nil, nil, fmt.Errorf("list physical-host interface %q addresses: %w", iface.Name, err)
		}

		for _, value := range addresses {
			prefix, err := netip.ParsePrefix(value.String())
			if err != nil {
				continue
			}

			address := prefix.Addr().Unmap()
			if !slices.Contains(local, address) {
				local = append(local, address)
			}

			if iface.Flags&net.FlagLoopback != 0 && !slices.Contains(loopback, address) {
				loopback = append(loopback, address)
			}
		}
	}

	return loopback, local, nil
}

func (actor *host) auditFlow(event flows.Event) {
	if event.Decision.Verdict != policy.VerdictDeny {
		return
	}

	nameSource := event.NameSource
	if nameSource == "" {
		nameSource = auditNameSourceNone
	}

	actor.daemon.appendAudit(audit.Event{
		ID:         0,
		Time:       time.Time{},
		Host:       actor.name,
		Kind:       auditKindFlow,
		Proto:      event.Proto,
		Dst:        event.Dst.String(),
		Name:       event.Name,
		NameSource: nameSource,
		Verdict:    event.Decision.Verdict.String(),
		Reason:     event.Decision.Reason.String(),
		Rule:       event.Decision.Rule,
		Generation: event.Decision.Generation,
		Count:      0,
		Gap:        false,
		Error:      "",
	})
}

func (actor *host) auditIntercept(event intercept.Event) {
	credential := event.Credential
	if credential == "" {
		actor.mu.Lock()
		if actor.credentialManager != nil {
			generation, names, ok := actor.credentialManager.Match(event.Domain)
			if ok && generation == event.RuleGeneration {
				credential = strings.Join(names, ",")
			}
		}
		actor.mu.Unlock()
	}

	actor.daemon.appendAudit(audit.Event{
		ID:         0,
		Time:       time.Time{},
		Host:       actor.name,
		Kind:       auditKindCredential,
		Proto:      event.Protocol,
		Dst:        event.Destination.String(),
		Name:       event.Domain,
		NameSource: "sni",
		Verdict:    event.Verdict,
		Reason:     event.Reason,
		Rule:       credential,
		Generation: event.RuleGeneration,
		Count:      0,
		Gap:        false,
		Error:      "",
	})
}

func (actor *host) auditDNS(
	state *policyState,
	name string,
	_ uint16,
	reason string,
	rule string,
) {
	decision := state.Name(name)

	actor.daemon.appendAudit(audit.Event{
		ID:         0,
		Time:       time.Time{},
		Host:       actor.name,
		Kind:       auditKindDNS,
		Proto:      auditKindDNS,
		Dst:        "",
		Name:       name,
		NameSource: "dns",
		Verdict:    policy.VerdictDeny.String(),
		Reason:     reason,
		Rule:       rule,
		Generation: decision.Generation,
		Count:      0,
		Gap:        false,
		Error:      "",
	})
}

func (daemon *Daemon) appendAudit(event audit.Event) {
	if daemon.audit == nil {
		return
	}

	if err := daemon.audit.Append(event); err != nil {
		daemon.logger.Warn("append egress audit event failed", logging.Err(err))
	}
}
