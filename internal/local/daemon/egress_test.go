package daemon

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	networkstack "github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/albertsko/sbxr/internal/local/config"
)

func TestEgressPolicyPrecedence(t *testing.T) {
	t.Parallel()

	effective := effectiveEgress(
		[]string{"192.0.2.0/24", "2001:db8::/32"},
		[]string{"192.0.2.64/26"},
	)

	policy, err := compileEgressPolicy(effective)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		address string
		allowed bool
	}{
		{address: "192.0.2.1", allowed: true},
		{address: "192.0.2.100", allowed: false},
		{address: "198.51.100.1", allowed: false},
		{address: "2001:db8::1", allowed: true},
	}

	for _, test := range cases {
		address := netip.MustParseAddr(test.address)
		if got := policy.allows(address); got != test.allowed {
			t.Errorf("allows(%s) = %t, want %t", address, got, test.allowed)
		}
	}
}

func TestPolicyDialerFixedDenies(t *testing.T) {
	t.Parallel()

	dialer := newPolicyDialer(
		[]netip.Addr{netip.MustParseAddr("127.0.0.2")},
		func(port uint16) bool { return port == 8080 },
	)
	if err := dialer.SetPolicy(effectiveEgress([]string{"0.0.0.0/0", "::/0"}, nil)); err != nil {
		t.Fatal(err)
	}

	for _, address := range []string{
		"127.0.0.1:443",
		"127.0.0.2:443",
		"[::1]:443",
		"192.0.2.10:8080",
	} {
		conn, err := dialer.DialContext(t.Context(), "tcp4", address)
		if conn != nil {
			_ = conn.Close()
		}

		if err == nil {
			t.Errorf("DialContext(%q) passed a fixed deny", address)
		}
	}
}

func TestRefusingResolver(t *testing.T) {
	t.Parallel()

	if _, err := (refusingResolver{}).Resolve(context.Background(), networkstack.DNSQuery{}); !errors.Is(err, errDNSRefused) {
		t.Fatalf("Resolve() error = %v, want errDNSRefused", err)
	}
}

func TestPolicyDialerAllowsRealNonLoopbackServer(t *testing.T) {
	t.Parallel()

	address := firstNonLoopbackIPv4(t)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", net.JoinHostPort(address.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	accepted := make(chan struct{})

	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_ = conn.Close()

			close(accepted)
		}
	}()

	dialer := newPolicyDialer(nil, nil)
	if err := dialer.SetPolicy(effectiveEgress([]string{address.String()}, nil)); err != nil {
		t.Fatal(err)
	}

	conn, err := dialer.DialContext(t.Context(), "tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	_ = conn.Close()

	select {
	case <-accepted:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
}

func effectiveEgress(allow, deny []string) config.EffectiveHost {
	result := config.EffectiveHost{}
	for _, rule := range allow {
		result.Egress.Allow = append(result.Egress.Allow, config.Attributed[config.EgressRule]{
			Value: config.EgressRule(rule),
		})
	}

	for _, rule := range deny {
		result.Egress.Deny = append(result.Egress.Deny, config.Attributed[config.EgressRule]{
			Value: config.EgressRule(rule),
		})
	}

	return result
}

func firstNonLoopbackIPv4(t *testing.T) netip.Addr {
	t.Helper()

	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}

	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}

		addresses, err := iface.Addrs()
		if err != nil {
			t.Fatal(err)
		}

		for _, value := range addresses {
			prefix, err := netip.ParsePrefix(value.String())
			if err == nil && prefix.Addr().Is4() && !prefix.Addr().IsLinkLocalUnicast() {
				return prefix.Addr()
			}
		}
	}

	t.Fatal("no non-loopback IPv4 address is available")

	return netip.Addr{}
}
