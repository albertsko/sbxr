package stack_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/network/link"
	networkstack "github.com/albertsko/sbxr/internal/host/network/stack"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	gvstack "gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)

const testTimeout = 5 * time.Second

func TestARPAndNDP(t *testing.T) {
	t.Parallel()

	dns := startDNSServer(t)
	fixture := newFixture(t, nil, dns.resolver())

	tests := []struct {
		name     string
		remote   netip.Addr
		local    netip.Addr
		protocol tcpip.NetworkProtocolNumber
		wantLink tcpip.LinkAddress
	}{
		{
			name:     "ARP",
			remote:   networkstack.GatewayIPv4,
			local:    networkstack.GuestIPv4,
			protocol: ipv4.ProtocolNumber,
			wantLink: link.GatewayMAC,
		},
		{
			name:     "NDP",
			remote:   networkstack.GatewayIPv6,
			local:    networkstack.GuestIPv6,
			protocol: ipv6.ProtocolNumber,
			wantLink: link.GatewayMAC,
		},
	}

	for _, tt := range tests {
		resolved := make(chan gvstack.LinkResolutionResult, 1)

		err := fixture.guest.GetLinkAddress(
			1,
			addressFromNetip(tt.remote),
			addressFromNetip(tt.local),
			tt.protocol,
			func(result gvstack.LinkResolutionResult) {
				resolved <- result
			},
		)
		if err != nil {
			if _, ok := err.(*tcpip.ErrWouldBlock); !ok {
				t.Fatalf("%s GetLinkAddress() error = %s", tt.name, err)
			}
		}

		select {
		case result := <-resolved:
			if result.Err != nil {
				t.Fatalf("%s link resolution error = %s", tt.name, result.Err)
			}

			if result.LinkAddress != tt.wantLink {
				t.Fatalf("%s link address = %s, want %s", tt.name, result.LinkAddress, tt.wantLink)
			}
		case <-time.After(testTimeout):
			t.Fatalf("timed out resolving %s gateway link address", tt.name)
		}
	}
}

func TestTCPAndUDPForwardersUseRealSockets(t *testing.T) {
	t.Parallel()

	tcpEcho := startTCPEcho(t)
	udpEcho := startUDPEcho(t)
	dns := startDNSServer(t)

	var tcp, udp atomic.Int32

	fixture := newActivityFixture(
		t,
		[]string{tcpEcho.address(), udpEcho.address()},
		dns.resolver(),
		func(kind string) func() {
			count := &tcp

			switch kind {
			case "egress_tcp":
			case "egress_udp":
				count = &udp
			default:
				t.Errorf("unexpected activity %q", kind)
			}

			count.Add(1)

			return func() { count.Add(-1) }
		},
	)

	tcpConn, err := gonet.DialContextTCP(
		t.Context(),
		fixture.guest,
		fullAddress(t, tcpEcho.listener.Addr()),
		ipv4.ProtocolNumber,
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = tcpConn.Close()
	})

	if err := tcpConn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	assertEcho(t, tcpConn, []byte("TCP through gVisor"))

	remote := fullAddress(t, udpEcho.conn.LocalAddr())

	udpConn, err := gonet.DialUDP(fixture.guest, nil, &remote, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = udpConn.Close()
	})

	if err := udpConn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	assertEcho(t, udpConn, []byte("UDP through gVisor"))

	stats := fixture.host.Stats()
	if stats.DialAttempts != 2 {
		t.Fatalf("dial attempts = %d, want 2", stats.DialAttempts)
	}

	if stats.TCPFlows != 1 || stats.UDPFlows != 1 {
		t.Fatalf("flow counts = TCP %d, UDP %d, want 1 each", stats.TCPFlows, stats.UDPFlows)
	}

	if tcp.Load() != 1 || udp.Load() != 1 {
		t.Fatalf("active TCP=%d UDP=%d, want one each", tcp.Load(), udp.Load())
	}

	fixture.host.Close()

	if tcp.Load() != 0 || udp.Load() != 0 {
		t.Fatal("active flows remain after stack shutdown")
	}
}

func TestDialGuestUsesOnlyTheGuestStack(t *testing.T) {
	t.Parallel()

	dns := startDNSServer(t)
	fixture := newFixture(t, nil, dns.resolver())

	const (
		tcpPort = 19100
		udpPort = 19101
	)

	tcpListener, err := gonet.ListenTCP(fixture.guest, tcpip.FullAddress{
		NIC:      1,
		Addr:     addressFromNetip(networkstack.GuestIPv4),
		Port:     tcpPort,
		LinkAddr: "",
	}, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = tcpListener.Close()
	})

	tcpServerDone := make(chan error, 1)

	go func() {
		conn, err := tcpListener.Accept()
		if err != nil {
			tcpServerDone <- err
			return
		}
		defer conn.Close()

		_, err = io.Copy(conn, conn)
		tcpServerDone <- err
	}()

	tcpConn, err := fixture.host.DialGuest(t.Context(), "tcp", tcpPort)
	if err != nil {
		t.Fatal(err)
	}

	assertEcho(t, tcpConn, []byte("host-to-guest-tcp"))

	if err := tcpConn.Close(); err != nil {
		t.Fatal(err)
	}

	if err := <-tcpServerDone; err != nil {
		t.Fatal(err)
	}

	udpServer, err := gonet.DialUDP(fixture.guest, &tcpip.FullAddress{
		NIC:      1,
		Addr:     addressFromNetip(networkstack.GuestIPv4),
		Port:     udpPort,
		LinkAddr: "",
	}, nil, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = udpServer.Close()
	})

	udpServerDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 256)

		n, peer, err := udpServer.ReadFrom(buf)
		if err == nil {
			_, err = udpServer.WriteTo(buf[:n], peer)
		}

		udpServerDone <- err
	}()

	udpConn, err := fixture.host.DialGuest(t.Context(), "udp", udpPort)
	if err != nil {
		t.Fatal(err)
	}

	assertEcho(t, udpConn, []byte("host-to-guest-udp"))

	if err := udpConn.Close(); err != nil {
		t.Fatal(err)
	}

	if err := <-udpServerDone; err != nil {
		t.Fatal(err)
	}
}

func TestDialGuestValidatesTarget(t *testing.T) {
	t.Parallel()

	dns := startDNSServer(t)
	fixture := newFixture(t, nil, dns.resolver())

	if _, err := fixture.host.DialGuest(t.Context(), "sctp", 80); err == nil {
		t.Fatal("DialGuest() accepted an unsupported network")
	}

	if _, err := fixture.host.DialGuest(t.Context(), "tcp", 0); err == nil {
		t.Fatal("DialGuest() accepted port zero")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := fixture.host.DialGuest(ctx, "udp", 80); !errors.Is(err, context.Canceled) {
		t.Fatalf("DialGuest() error = %v, want context cancellation", err)
	}
}

func TestDNSInterceptsArbitraryDestinations(t *testing.T) {
	t.Parallel()

	dns := startDNSServer(t)
	releases := make(chan string, 4)
	starts := make(chan struct{}, 4)
	fixture := newActivityFixture(t, nil, dns.resolver(), func(kind string) func() {
		starts <- struct{}{}
		return func() { releases <- kind }
	})
	query := dnsQuery()

	udpRemote := tcpip.FullAddress{
		Addr: addressFromNetip(netip.MustParseAddr("203.0.113.53")),
		Port: 53,
	}

	udpConn, err := gonet.DialUDP(fixture.guest, nil, &udpRemote, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = udpConn.Close()
	})

	if err := udpConn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	if _, err := udpConn.Write(query); err != nil {
		t.Fatal(err)
	}

	udpResponse := make([]byte, len(query))
	if _, err := io.ReadFull(udpConn, udpResponse); err != nil {
		t.Fatal(err)
	}

	assertDNSResponse(t, udpResponse)

	tcpRemote := tcpip.FullAddress{
		Addr: addressFromNetip(netip.MustParseAddr("2001:db8::53")),
		Port: 53,
	}

	tcpConn, err := gonet.DialContextTCP(t.Context(), fixture.guest, tcpRemote, ipv6.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = tcpConn.Close()
	})

	if err := tcpConn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	var size [2]byte
	binary.BigEndian.PutUint16(size[:], uint16(len(query)))

	if _, err := tcpConn.Write(append(size[:], query...)); err != nil {
		t.Fatal(err)
	}

	if _, err := io.ReadFull(tcpConn, size[:]); err != nil {
		t.Fatal(err)
	}

	tcpResponse := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(tcpConn, tcpResponse); err != nil {
		t.Fatal(err)
	}

	assertDNSResponse(t, tcpResponse)

	for range 2 {
		select {
		case <-starts:
		case <-time.After(testTimeout):
			t.Fatal("DNS activity was not acquired")
		}

		select {
		case kind := <-releases:
			if kind != "dns_queries" {
				t.Fatalf("DNS counted as %q", kind)
			}
		case <-time.After(testTimeout):
			t.Fatal("DNS activity survived the response on an idle socket")
		}
	}

	if _, err := tcpConn.Write([]byte{0}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-starts:
	case <-time.After(testTimeout):
		t.Fatal("incomplete next DNS header did not acquire activity")
	}

	if err := tcpConn.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-releases:
	case <-time.After(testTimeout):
		t.Fatal("incomplete DNS query survived connection close")
	}

	stats := fixture.host.Stats()
	if stats.DNSQueries != 2 {
		t.Fatalf("DNS queries = %d, want 2", stats.DNSQueries)
	}

	if stats.DialAttempts != 0 {
		t.Fatalf("general dial attempts = %d, want 0", stats.DialAttempts)
	}
}

func TestMTUBoundaryAndOversizeDrop(t *testing.T) {
	t.Parallel()

	udpEcho := startUDPEcho(t)
	dns := startDNSServer(t)
	fixture := newFixture(t, []string{udpEcho.address()}, dns.resolver())

	remote := fullAddress(t, udpEcho.conn.LocalAddr())

	conn, err := gonet.DialUDP(fixture.guest, nil, &remote, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = conn.Close()
	})

	if err := conn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	payload := bytes.Repeat([]byte{0x5a}, 1472)
	assertEcho(t, conn, payload)

	before := fixture.hostLink.Stats().InboundDrops.Oversize

	file, err := fixture.guestLink.DetachDescriptor()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := file.Write(make([]byte, link.MaxFrameSize+1)); err != nil {
		t.Fatal(err)
	}

	if err := fixture.guestLink.AttachDescriptor(file); err != nil {
		t.Fatal(err)
	}

	if err := fixture.guestLink.SetState(link.StateActive); err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool {
		return fixture.hostLink.Stats().InboundDrops.Oversize > before
	})
}

func TestDetachReattachWhileUDPTrafficFlows(t *testing.T) {
	t.Parallel()

	udpEcho := startUDPEcho(t)
	dns := startDNSServer(t)
	fixture := newFixture(t, []string{udpEcho.address()}, dns.resolver())

	remote := fullAddress(t, udpEcho.conn.LocalAddr())

	conn, err := gonet.DialUDP(fixture.guest, nil, &remote, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = conn.Close()
	})

	if err := conn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	assertEcho(t, conn, []byte("before detach"))

	file, err := fixture.hostLink.DetachDescriptor()
	if err != nil {
		t.Fatal(err)
	}

	before := fixture.hostLink.Stats().InboundDrops.Closed

	for range 16 {
		if _, err := conn.Write([]byte("during detach")); err != nil {
			t.Fatal(err)
		}
	}

	if err := fixture.hostLink.AttachDescriptor(file); err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool {
		return fixture.hostLink.Stats().InboundDrops.Closed > before
	})

	if err := fixture.hostLink.SetState(link.StateActive); err != nil {
		t.Fatal(err)
	}

	fresh, err := gonet.DialUDP(fixture.guest, nil, &remote, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = fresh.Close()
	})

	if err := fresh.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	assertEcho(t, fresh, []byte("after reattach"))
}

func TestClosedStateDialsNothing(t *testing.T) {
	t.Parallel()

	tcpEcho := startTCPEcho(t)
	dns := startDNSServer(t)

	fixture := newFixture(t, []string{tcpEcho.address()}, dns.resolver())
	if err := fixture.hostLink.SetState(link.StateClosed); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	conn, err := gonet.DialContextTCP(
		ctx,
		fixture.guest,
		fullAddress(t, tcpEcho.listener.Addr()),
		ipv4.ProtocolNumber,
	)
	if err == nil {
		_ = conn.Close()

		t.Fatal("TCP dial succeeded while link was closed")
	}

	if got := fixture.host.Stats().DialAttempts; got != 0 {
		t.Fatalf("dial attempts = %d, want 0", got)
	}

	if got := tcpEcho.accepted.Load(); got != 0 {
		t.Fatalf("real listener accepted %d connections, want 0", got)
	}
}

type fixture struct {
	host      *networkstack.Stack
	hostLink  *link.Endpoint
	guest     *gvstack.Stack
	guestLink *link.Endpoint
}

func newFixture(t *testing.T, allowed []string, resolver networkstack.Resolver) *fixture {
	t.Helper()
	return newActivityFixture(t, allowed, resolver, nil)
}

func newActivityFixture(
	t *testing.T,
	allowed []string,
	resolver networkstack.Resolver,
	acquire func(string) func(),
) *fixture {
	t.Helper()
	hostFile, guestFile := socketPair(t)

	hostLink, err := link.New(link.Options{LinkAddress: link.GatewayMAC, QueueDepth: 32})
	if err != nil {
		t.Fatal(err)
	}

	if err := hostLink.AttachDescriptor(hostFile); err != nil {
		t.Fatal(err)
	}

	allowedSet := make(map[string]struct{}, len(allowed))
	for _, address := range allowed {
		allowedSet[address] = struct{}{}
	}

	host, err := networkstack.New(t.Context(), networkstack.Options{
		AcquireActivity: acquire,
		Link:            hostLink,
		Dialer:          &allowlistDialer{allowed: allowedSet},
		Resolver:        resolver,
		UDPIdleTimeout:  testTimeout,
		DialTimeout:     testTimeout,
		ResolverTimeout: testTimeout,
	})
	if err != nil {
		t.Fatal(err)
	}

	guestLink, err := link.New(link.Options{LinkAddress: link.GuestMAC, QueueDepth: 32})
	if err != nil {
		t.Fatal(err)
	}

	if err := guestLink.AttachDescriptor(guestFile); err != nil {
		t.Fatal(err)
	}

	guest := newGuestStack(t, guestLink)

	if err := hostLink.SetState(link.StateActive); err != nil {
		t.Fatal(err)
	}

	if err := guestLink.SetState(link.StateActive); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		guest.Close()
		host.Close()
	})

	return &fixture{
		host:      host,
		hostLink:  hostLink,
		guest:     guest,
		guestLink: guestLink,
	}
}

func newGuestStack(t *testing.T, endpoint gvstack.LinkEndpoint) *gvstack.Stack {
	t.Helper()

	dad := gvstack.DefaultDADConfigurations()
	dad.DupAddrDetectTransmits = 0

	guest := gvstack.New(gvstack.Options{
		NetworkProtocols: []gvstack.NetworkProtocolFactory{
			arp.NewProtocol,
			ipv4.NewProtocolWithOptions(ipv4.Options{
				AllowExternalLoopbackTraffic: true,
			}),
			ipv6.NewProtocolWithOptions(ipv6.Options{
				NDPConfigs:                   ipv6.DefaultNDPConfigurations(),
				DADConfigs:                   dad,
				AllowExternalLoopbackTraffic: true,
			}),
		},
		TransportProtocols: []gvstack.TransportProtocolFactory{
			tcp.NewProtocol,
			udp.NewProtocol,
		},
	})
	if err := guest.CreateNIC(1, endpoint); err != nil {
		guest.Close()
		t.Fatalf("create guest NIC: %s", err)
	}

	addresses := []tcpip.ProtocolAddress{
		{
			Protocol: ipv4.ProtocolNumber,
			AddressWithPrefix: tcpip.AddressWithPrefix{
				Address:   addressFromNetip(networkstack.GuestIPv4),
				PrefixLen: 24,
			},
		},
		{
			Protocol: ipv6.ProtocolNumber,
			AddressWithPrefix: tcpip.AddressWithPrefix{
				Address:   addressFromNetip(networkstack.GuestIPv6),
				PrefixLen: 64,
			},
		},
	}
	for _, address := range addresses {
		if err := guest.AddProtocolAddress(1, address, gvstack.AddressProperties{}); err != nil {
			guest.Close()
			t.Fatalf("add guest address: %s", err)
		}
	}

	guest.SetRouteTable([]tcpip.Route{
		{
			Destination: header.IPv4EmptySubnet,
			Gateway:     addressFromNetip(networkstack.GatewayIPv4),
			NIC:         1,
		},
		{
			Destination: header.IPv6EmptySubnet,
			Gateway:     addressFromNetip(networkstack.GatewayIPv6),
			NIC:         1,
		},
	})

	return guest
}

type allowlistDialer struct {
	allowed map[string]struct{}
	dialer  net.Dialer
}

func (d *allowlistDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if _, ok := d.allowed[address]; !ok {
		return nil, fmt.Errorf("test address %s is not allowed", address)
	}

	conn, err := d.dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, fmt.Errorf("dial allowed test address: %w", err)
	}

	return conn, nil
}

type udpResolver struct {
	address string
	dialer  net.Dialer
}

func (r *udpResolver) Resolve(ctx context.Context, query networkstack.DNSQuery) ([]byte, error) {
	conn, err := r.dialer.DialContext(ctx, "udp4", r.address)
	if err != nil {
		return nil, fmt.Errorf("dial test DNS server: %w", err)
	}
	defer conn.Close()

	if _, err := conn.Write(query.Message); err != nil {
		return nil, fmt.Errorf("write test DNS query: %w", err)
	}

	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetReadDeadline(deadline); err != nil {
			return nil, fmt.Errorf("set test DNS deadline: %w", err)
		}
	}

	response := make([]byte, maxUDPPacketSize)

	n, err := conn.Read(response)
	if err != nil {
		return nil, fmt.Errorf("read test DNS response: %w", err)
	}

	return response[:n], nil
}

const maxUDPPacketSize = 65535

type tcpEchoServer struct {
	listener net.Listener
	accepted atomic.Uint64
}

func startTCPEcho(t *testing.T) *tcpEchoServer {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	server := &tcpEchoServer{listener: listener}

	var (
		done = make(chan struct{})
		wg   sync.WaitGroup
	)
	go func() {
		defer close(done)

		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			server.accepted.Add(1)
			wg.Go(func() {
				defer conn.Close()

				buf := make([]byte, link.IPMTU)
				for {
					n, err := conn.Read(buf)
					if err != nil {
						return
					}

					if err := writeFull(conn, buf[:n]); err != nil {
						return
					}
				}
			})
		}
	}()

	t.Cleanup(func() {
		_ = listener.Close()

		<-done
		wg.Wait()
	})

	return server
}

func (s *tcpEchoServer) address() string {
	return s.listener.Addr().String()
}

type udpEchoServer struct {
	conn net.PacketConn
}

func startUDPEcho(t *testing.T) *udpEchoServer {
	t.Helper()

	var listenConfig net.ListenConfig

	conn, err := listenConfig.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)

		buf := make([]byte, maxUDPPacketSize)
		for {
			n, address, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}

			if _, err := conn.WriteTo(buf[:n], address); err != nil {
				return
			}
		}
	}()

	t.Cleanup(func() {
		_ = conn.Close()

		<-done
	})

	return &udpEchoServer{conn: conn}
}

func (s *udpEchoServer) address() string {
	return s.conn.LocalAddr().String()
}

type dnsServer struct {
	conn net.PacketConn
}

func startDNSServer(t *testing.T) *dnsServer {
	t.Helper()

	var listenConfig net.ListenConfig

	conn, err := listenConfig.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)

		buf := make([]byte, maxUDPPacketSize)
		for {
			n, address, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}

			if n < 12 {
				continue
			}

			response := append([]byte(nil), buf[:n]...)

			response[2] |= 0x80
			if _, err := conn.WriteTo(response, address); err != nil {
				return
			}
		}
	}()

	t.Cleanup(func() {
		_ = conn.Close()

		<-done
	})

	return &dnsServer{conn: conn}
}

func (s *dnsServer) resolver() networkstack.Resolver {
	return &udpResolver{address: s.conn.LocalAddr().String()}
}

func socketPair(t *testing.T) (*os.File, *os.File) {
	t.Helper()

	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	return os.NewFile(uintptr(descriptors[0]), "host-unixgram"),
		os.NewFile(uintptr(descriptors[1]), "guest-unixgram")
}

func fullAddress(t *testing.T, address net.Addr) tcpip.FullAddress {
	t.Helper()

	switch address := address.(type) {
	case *net.TCPAddr:
		ip, ok := netip.AddrFromSlice(address.IP)
		if !ok {
			t.Fatalf("invalid TCP address %s", address)
		}

		return tcpip.FullAddress{Addr: addressFromNetip(ip.Unmap()), Port: uint16(address.Port)}
	case *net.UDPAddr:
		ip, ok := netip.AddrFromSlice(address.IP)
		if !ok {
			t.Fatalf("invalid UDP address %s", address)
		}

		return tcpip.FullAddress{Addr: addressFromNetip(ip.Unmap()), Port: uint16(address.Port)}
	default:
		t.Fatalf("unsupported address type %T", address)
		return tcpip.FullAddress{}
	}
}

func addressFromNetip(address netip.Addr) tcpip.Address {
	if address.Is4() {
		return tcpip.AddrFrom4(address.As4())
	}

	return tcpip.AddrFrom16(address.As16())
}

func assertEcho(t *testing.T, conn net.Conn, payload []byte) {
	t.Helper()

	if _, err := conn.Write(payload); err != nil {
		t.Fatal(err)
	}

	response := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, response); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(response, payload) {
		t.Fatalf("response does not match %d-byte payload", len(payload))
	}
}

func dnsQuery() []byte {
	query := make([]byte, 17)
	binary.BigEndian.PutUint16(query[0:2], 0x1234)
	binary.BigEndian.PutUint16(query[4:6], 1)
	query[12] = 0
	binary.BigEndian.PutUint16(query[13:15], 1)
	binary.BigEndian.PutUint16(query[15:17], 1)

	return query
}

func assertDNSResponse(t *testing.T, response []byte) {
	t.Helper()

	if len(response) < 12 {
		t.Fatalf("DNS response size = %d, want at least 12", len(response))
	}

	if response[2]&0x80 == 0 {
		t.Fatal("DNS response lacks the response bit")
	}
}

func writeFull(writer io.Writer, data []byte) error {
	for len(data) != 0 {
		n, err := writer.Write(data)
		if err != nil {
			return fmt.Errorf("write test buffer: %w", err)
		}

		if n == 0 {
			return io.ErrShortWrite
		}

		data = data[n:]
	}

	return nil
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()

	deadline := time.Now().Add(testTimeout)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for condition")
		}

		runtime.Gosched()
	}
}
