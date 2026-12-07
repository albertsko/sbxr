package network

import (
	"net"
	"net/netip"
	"testing"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

func TestDarwinRouteFallbackServer(t *testing.T) {
	t.Parallel()

	state := dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{
		netip.MustParseAddrPort("[2001:db8::1]:53"), netip.MustParseAddrPort("10.9.0.1:53"),
	}}}

	err := completeDNSRoutes(&state, func(address netip.Addr) (*net.Interface, error) {
		if address.Is6() {
			return nil, unix.ESRCH
		}

		return &net.Interface{Index: 7, Name: "utun7"}, nil
	})
	if err != nil {
		t.Fatalf("reachable second server discarded: %v", err)
	}

	if state.Default.IfIndex != 7 || !state.VPNDefault || state.Default.Servers[0].String() != "10.9.0.1:53" ||
		len(state.Default.Servers) != 2 {
		t.Fatalf("fallback snapshot = %+v", state)
	}
}

func TestDarwinRouteReadInterrupted(t *testing.T) {
	t.Parallel()

	iface, err := net.InterfaceByName("lo0")
	if err != nil {
		t.Fatal(err)
	}

	request := &route.RouteMessage{Version: unix.RTM_VERSION, Type: unix.RTM_GET, ID: 42, Seq: 17, Index: iface.Index}

	wire, err := request.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	interrupted := false

	got, err := routeReplyInterface(request, func(buffer []byte) (int, error) {
		if !interrupted {
			interrupted = true
			return 0, unix.EINTR
		}

		return copy(buffer, wire), nil
	})
	if err != nil {
		t.Fatalf("interrupted route lookup failed: %v", err)
	}

	if got.Index != iface.Index {
		t.Fatalf("interface = %+v, want lo0", got)
	}
}
