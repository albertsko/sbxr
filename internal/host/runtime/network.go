package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"time"

	"github.com/albertsko/sbxr/internal/host/config"
	"github.com/albertsko/sbxr/internal/host/credential"
	"github.com/albertsko/sbxr/internal/host/httpsproxy"
	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/host/network/policy"
	"github.com/albertsko/sbxr/internal/host/network/resolver"
	"github.com/albertsko/sbxr/internal/host/network/stack"
)

type traffic struct {
	*policy.Policy
	routes     *resolver.Resolver
	ready      chan struct{}
	publish    []string
	restricted bool
}

func (t *traffic) Published() []string { return t.publish }
func (t *traffic) Ready()              { close(t.ready) }

func (t *traffic) Allow(ip netip.Addr) bool {
	if !t.Policy.Allow(ip) {
		return false
	}

	if !t.restricted {
		return true
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	return t.routes.Refresh(ctx) == nil && t.Policy.Allow(ip)
}

// A guest may reuse a TLS session across VPN or split-DNS changes.
func (t *traffic) Granted(host string, ip netip.Addr) bool {
	return t.Allow(ip) && t.Policy.Granted(host, ip)
}

type mediated struct {
	*traffic
	*httpsproxy.Proxy
}

func (m mediated) Allow(ip netip.Addr) bool {
	if !m.traffic.Allow(ip) {
		return false
	}

	if ip.Is4() {
		return true
	}

	// TLS interception accepts the guest connection before dialing upstream.
	// Check the host route without sending packets so clients can fall back to IPv4.
	conn, err := net.DialUDP("udp6", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 443)))
	if err != nil {
		return false
	}

	_ = conn.Close()

	return true
}

func connectNetwork(ctx context.Context, settings config.Settings, grants *credential.Resolver) (*os.File, []byte, error) {
	t := &traffic{
		Policy: nil, routes: nil, ready: make(chan struct{}), publish: settings.Publish,
		restricted: settings.Egress != "all" || len(settings.Credentials) != 0,
	}
	t.routes = resolver.New(func() { t.Invalidate() })
	t.Policy = policy.New(settings, t.routes)

	var (
		handler stack.Policy = t
		ca      []byte
	)

	if len(settings.Credentials) != 0 {
		proxy, err := httpsproxy.New(t.Granted, grants.Has, grants.Resolve)
		if err != nil {
			return nil, nil, fmt.Errorf("prepare boot CA: %w", err)
		}

		ca = proxy.CA()
		handler = mediated{traffic: t, Proxy: proxy}
	}

	link, file, err := network.NewEthernet()
	if err != nil {
		return nil, nil, fmt.Errorf("connect guest network: %w", err)
	}

	done := make(chan error, 1)
	go func() { done <- stack.Serve(ctx, link, handler) }()

	select {
	case <-t.ready:
		return file, ca, nil
	case err := <-done:
		_ = file.Close()
		return nil, nil, fmt.Errorf("start network: %w", err)
	case <-time.After(5 * time.Second):
		_ = file.Close()
		return nil, nil, errors.New("network initialization timed out")
	}
}
