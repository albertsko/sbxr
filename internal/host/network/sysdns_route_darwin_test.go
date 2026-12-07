package network

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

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

	got, err := routeReplyInterface(t.Context(), request, func(buffer []byte) (int, error) {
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

func TestDarwinRouteReadDeadline(t *testing.T) {
	t.Parallel()

	started := time.Now()

	_, err := routeReplyInterface(t.Context(), &route.RouteMessage{}, func([]byte) (int, error) {
		if time.Since(started) > 1500*time.Millisecond {
			return 0, unix.EIO
		}

		time.Sleep(time.Millisecond)

		return 0, unix.EINTR
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("continuous interrupted reads escaped deadline: %v", err)
	}
}

func TestDarwinRouteReadCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())

	_, err := routeReplyInterface(ctx, &route.RouteMessage{}, func([]byte) (int, error) {
		cancel()
		return 0, unix.EINTR
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("route read ignored cancellation: %v", err)
	}
}
