// Package stack provides one policy-neutral gVisor network stack per host VM.
package stack

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/albertsko/sbxr/internal/host/network/link"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	gvstack "gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

const (
	nicID                  tcpip.NICID = 1
	defaultTCPMaxInFlight              = 128
	defaultDialTimeout                 = 30 * time.Second
	defaultResolverTimeout             = 10 * time.Second
	defaultUDPIdleTimeout              = 2 * time.Minute
	maxDNSMessageSize                  = 65535
)

var (
	// GatewayIPv4 is the C3 IPv4 gateway and resolver address.
	GatewayIPv4 = netip.MustParseAddr(guestapi.GatewayIPv4)
	// GuestIPv4 is the C3 guest IPv4 address.
	GuestIPv4 = netip.MustParsePrefix(guestapi.GuestIPv4Prefix).Addr()
	// GatewayIPv6 is the C3 IPv6 gateway and resolver address.
	GatewayIPv6 = netip.MustParseAddr(guestapi.GatewayIPv6)
	// GuestIPv6 is the C3 guest IPv6 address.
	GuestIPv6 = netip.MustParsePrefix(guestapi.GuestIPv6Prefix).Addr()
)

// Dialer is the only interface through which the stack opens physical sockets.
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// FlowHandler authorizes and relays guest flows to their original destinations.
type FlowHandler interface {
	HandleTCP(ctx context.Context, guest net.Conn, dst netip.AddrPort, reset func()) error
	HandleUDP(ctx context.Context, guest net.Conn, dst netip.AddrPort, reset func()) error
}

// DNSQuery describes an intercepted DNS request.
type DNSQuery struct {
	Transport   string
	Destination netip.AddrPort
	Message     []byte
}

// Resolver handles DNS requests intercepted before the general forwarders.
type Resolver interface {
	Resolve(ctx context.Context, query DNSQuery) ([]byte, error)
}

// Options configures a Stack.
type Options struct {
	// AcquireActivity runs before dispatch. A nil release refuses the flow.
	//exhaustruct:optional
	AcquireActivity func(string) func()
	Link            *link.Endpoint
	Dialer          Dialer
	FlowHandler     FlowHandler
	Resolver        Resolver
	TCPMaxInFlight  int
	DialTimeout     time.Duration
	ResolverTimeout time.Duration
	UDPIdleTimeout  time.Duration
}

// Stats is a snapshot of forwarding counters.
type Stats struct {
	DialAttempts uint64
	DialErrors   uint64
	DNSQueries   uint64
	DNSErrors    uint64
	TCPFlows     uint64
	UDPFlows     uint64
}

// Stack owns a gVisor network stack and its forwarding goroutines.
type Stack struct {
	acquireActivity func(string) func()
	link            *link.Endpoint
	netstack        *gvstack.Stack
	dialer          Dialer
	flowHandler     FlowHandler
	resolver        Resolver

	dialTimeout     time.Duration
	resolverTimeout time.Duration
	udpIdleTimeout  time.Duration

	ctx    context.Context
	cancel context.CancelFunc

	flowMu  sync.Mutex
	flows   sync.WaitGroup
	closing bool
	close   sync.Once

	stats stackStats
}

// New creates a dual-stack gateway with TCP, UDP, ARP, and NDP enabled.
func New(ctx context.Context, opts Options) (*Stack, error) {
	if ctx == nil {
		return nil, errors.New("context is required")
	}

	if opts.Link == nil {
		return nil, errors.New("network link is required")
	}

	if opts.FlowHandler == nil && opts.Dialer == nil {
		return nil, errors.New("network flow handler is required")
	}

	if opts.Resolver == nil {
		return nil, errors.New("DNS resolver is required")
	}

	if opts.TCPMaxInFlight == 0 {
		opts.TCPMaxInFlight = defaultTCPMaxInFlight
	}

	if opts.TCPMaxInFlight < 0 {
		return nil, errors.New("TCP maximum in-flight count must be positive")
	}

	if opts.DialTimeout == 0 {
		opts.DialTimeout = defaultDialTimeout
	}

	if opts.DialTimeout < 0 {
		return nil, errors.New("dial timeout must be positive")
	}

	if opts.ResolverTimeout == 0 {
		opts.ResolverTimeout = defaultResolverTimeout
	}

	if opts.ResolverTimeout < 0 {
		return nil, errors.New("resolver timeout must be positive")
	}

	if opts.UDPIdleTimeout == 0 {
		opts.UDPIdleTimeout = defaultUDPIdleTimeout
	}

	if opts.UDPIdleTimeout < 0 {
		return nil, errors.New("UDP idle timeout must be positive")
	}

	dad := gvstack.DefaultDADConfigurations()
	dad.DupAddrDetectTransmits = 0

	ipv4Options := ipv4.Options{}
	ipv4Options.AllowExternalLoopbackTraffic = true
	ipv6Options := ipv6.Options{}
	ipv6Options.NDPConfigs = ipv6.DefaultNDPConfigurations()
	ipv6Options.DADConfigs = dad
	ipv6Options.AllowExternalLoopbackTraffic = true

	gvisorOptions := gvstack.Options{}
	gvisorOptions.NetworkProtocols = []gvstack.NetworkProtocolFactory{
		arp.NewProtocol,
		ipv4.NewProtocolWithOptions(ipv4Options),
		ipv6.NewProtocolWithOptions(ipv6Options),
	}
	gvisorOptions.TransportProtocols = []gvstack.TransportProtocolFactory{
		tcp.NewProtocol,
		udp.NewProtocol,
	}
	netstack := gvstack.New(gvisorOptions)

	stackCtx, cancel := context.WithCancel(ctx)

	acquire := opts.AcquireActivity
	if acquire == nil {
		acquire = func(string) func() { return func() {} }
	}

	s := &Stack{
		acquireActivity: acquire,
		link:            opts.Link,
		netstack:        netstack,
		dialer:          opts.Dialer,
		flowHandler:     opts.FlowHandler,
		resolver:        opts.Resolver,
		dialTimeout:     opts.DialTimeout,
		resolverTimeout: opts.ResolverTimeout,
		udpIdleTimeout:  opts.UDPIdleTimeout,
		ctx:             stackCtx,
		cancel:          cancel,
		flowMu:          sync.Mutex{},
		flows:           sync.WaitGroup{},
		closing:         false,
		close:           sync.Once{},
		stats:           stackStats{},
	}
	if s.flowHandler == nil {
		s.flowHandler = &directFlowHandler{stack: s}
	}

	if err := s.configure(opts.TCPMaxInFlight); err != nil {
		cancel()
		netstack.Close()

		return nil, err
	}

	return s, nil
}

func (s *Stack) configure(tcpMaxInFlight int) error {
	if err := s.netstack.CreateNIC(nicID, s.link); err != nil {
		return fmt.Errorf("create network NIC: %s", err)
	}

	if err := s.netstack.SetPromiscuousMode(nicID, true); err != nil {
		return fmt.Errorf("enable network NIC promiscuous mode: %s", err)
	}

	if err := s.netstack.SetSpoofing(nicID, true); err != nil {
		return fmt.Errorf("enable network NIC spoofing: %s", err)
	}

	addresses := []tcpip.ProtocolAddress{
		{
			Protocol: ipv4.ProtocolNumber,
			AddressWithPrefix: tcpip.AddressWithPrefix{
				Address:   addressFromNetip(GatewayIPv4),
				PrefixLen: 24,
			},
		},
		{
			Protocol: ipv6.ProtocolNumber,
			AddressWithPrefix: tcpip.AddressWithPrefix{
				Address:   addressFromNetip(GatewayIPv6),
				PrefixLen: 64,
			},
		},
	}
	for _, address := range addresses {
		if err := s.netstack.AddProtocolAddress(nicID, address, gvstack.AddressProperties{}); err != nil {
			return fmt.Errorf("add gateway address %s: %s", address.AddressWithPrefix, err)
		}
	}

	s.netstack.SetRouteTable([]tcpip.Route{
		{
			RouteEntry:  tcpip.RouteEntry{},
			Destination: header.IPv4EmptySubnet,
			Gateway:     tcpip.Address{},
			NIC:         nicID,
			SourceHint:  tcpip.Address{},
			MTU:         0,
		},
		{
			RouteEntry:  tcpip.RouteEntry{},
			Destination: header.IPv6EmptySubnet,
			Gateway:     tcpip.Address{},
			NIC:         nicID,
			SourceHint:  tcpip.Address{},
			MTU:         0,
		},
	})

	tcpForwarder := tcp.NewForwarder(s.netstack, 0, tcpMaxInFlight, s.handleTCP)
	s.netstack.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpForwarder.HandlePacket)
	udpForwarder := udp.NewForwarder(s.netstack, s.handleUDP)
	s.netstack.SetTransportProtocolHandler(udp.ProtocolNumber, udpForwarder.HandlePacket)

	return nil
}

// Close stops forwarding and waits for every owned flow goroutine.
func (s *Stack) Close() {
	s.close.Do(func() {
		s.cancel()
		_ = s.link.SetState(link.StateClosed)

		s.flowMu.Lock()
		s.closing = true
		s.flowMu.Unlock()

		s.netstack.Close()
		s.flows.Wait()
	})
}

// Stats returns a snapshot of forwarding counters.
func (s *Stack) Stats() Stats {
	return s.stats.snapshot()
}

// Netstack returns the owned gVisor stack for controlled host-side consumers.
func (s *Stack) Netstack() *gvstack.Stack {
	return s.netstack
}

// DialGuest opens a connection through this stack to the guest IPv4 address.
func (s *Stack) DialGuest(ctx context.Context, network string, port uint16) (net.Conn, error) {
	if ctx == nil {
		return nil, errors.New("context is required")
	}

	if port == 0 {
		return nil, errors.New("guest port must be between 1 and 65535")
	}

	remote := tcpip.FullAddress{
		NIC:      nicID,
		Addr:     addressFromNetip(GuestIPv4),
		Port:     port,
		LinkAddr: "",
	}

	switch network {
	case "tcp":
		conn, err := gonet.DialContextTCP(ctx, s.netstack, remote, ipv4.ProtocolNumber)
		if err != nil {
			return nil, fmt.Errorf("dial guest TCP port %d: %w", port, err)
		}

		return conn, nil
	case "udp":
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("dial guest UDP port %d: %w", port, err)
		}

		conn, err := gonet.DialUDP(s.netstack, nil, &remote, ipv4.ProtocolNumber)
		if err != nil {
			return nil, fmt.Errorf("dial guest UDP port %d: %w", port, err)
		}

		if err := ctx.Err(); err != nil {
			_ = conn.Close()

			return nil, fmt.Errorf("dial guest UDP port %d: %w", port, err)
		}

		return conn, nil
	default:
		return nil, fmt.Errorf("guest network %q is unsupported: use tcp or udp", network)
	}
}

func (s *Stack) beginFlow() bool {
	s.flowMu.Lock()
	defer s.flowMu.Unlock()

	if s.closing {
		return false
	}

	s.flows.Add(1)

	return true
}

func (s *Stack) endFlow() {
	s.flows.Done()
}

func (s *Stack) handleTCP(request *tcp.ForwarderRequest) {
	if !s.beginFlow() {
		request.Complete(true)
		return
	}
	defer s.endFlow()

	id := request.ID()
	if id.LocalPort == 53 {
		release := s.acquireActivity("dns_queries")
		if release == nil {
			request.Complete(true)
			return
		}

		s.handleTCPDNS(request, id, release)

		return
	}

	release := s.acquireActivity("egress_tcp")
	if release == nil {
		request.Complete(true)
		return
	}
	defer release()

	var queue waiter.Queue

	endpoint, tcpErr := request.CreateEndpoint(&queue)
	if tcpErr != nil {
		request.Complete(true)
		return
	}

	request.Complete(false)

	s.stats.tcpFlows.Add(1)
	s.stats.dialAttempts.Add(1)

	guest := gonet.NewTCPConn(&queue, endpoint)
	defer func() {
		_ = guest.Close()
	}()

	var reset sync.Once

	resetGuest := func() {
		reset.Do(func() {
			endpoint.Abort()

			_ = guest.Close()
		})
	}

	if err := s.flowHandler.HandleTCP(s.ctx, guest, destination(id), resetGuest); err != nil {
		s.stats.dialErrors.Add(1)
		resetGuest()
	}
}

func (s *Stack) handleTCPDNS(request *tcp.ForwarderRequest, id gvstack.TransportEndpointID, release func()) {
	var queue waiter.Queue

	endpoint, tcpErr := request.CreateEndpoint(&queue)
	request.Complete(false)

	if tcpErr != nil {
		release()
		return
	}

	guest := gonet.NewTCPConn(&queue, endpoint)
	s.serveTCPDNS(guest, id, release)
}

func (s *Stack) handleUDP(request *udp.ForwarderRequest) bool {
	if !s.beginFlow() {
		return true
	}

	id := request.ID()

	kind := "egress_udp"
	if id.LocalPort == 53 {
		kind = "dns_queries"
	}

	release := s.acquireActivity(kind)
	if release == nil {
		s.endFlow()
		return true
	}

	var queue waiter.Queue

	endpoint, udpErr := request.CreateEndpoint(&queue)
	if udpErr != nil {
		release()
		s.endFlow()

		return false
	}

	guest := gonet.NewUDPConn(&queue, endpoint)

	go func() {
		defer s.endFlow()

		if id.LocalPort == 53 {
			s.serveUDPDNS(guest, id, release)
			return
		}

		defer release()
		defer func() {
			_ = guest.Close()
		}()

		s.stats.udpFlows.Add(1)
		s.stats.dialAttempts.Add(1)

		var reset sync.Once

		resetGuest := func() {
			reset.Do(func() {
				endpoint.Abort()

				_ = guest.Close()
			})
		}

		if err := s.flowHandler.HandleUDP(s.ctx, guest, destination(id), resetGuest); err != nil {
			s.stats.dialErrors.Add(1)
			resetGuest()
		}
	}()

	return true
}

func (s *Stack) dial(
	ctx context.Context,
	dst netip.AddrPort,
	protocol tcpip.TransportProtocolNumber,
) (net.Conn, error) {
	network := networkName(dst.Addr(), protocol)
	address := net.JoinHostPort(dst.Addr().String(), strconv.Itoa(int(dst.Port())))

	ctx, cancel := context.WithTimeout(ctx, s.dialTimeout)
	defer cancel()

	var (
		conn    net.Conn
		dialErr error
	)

	ran := s.link.WithActive(func() {
		conn, dialErr = s.dialer.DialContext(ctx, network, address)
	})
	if !ran {
		return nil, link.ErrInvalidState
	}

	if dialErr != nil {
		s.stats.dialErrors.Add(1)
		return nil, fmt.Errorf("dial %s %s: %w", network, address, dialErr)
	}

	return conn, nil
}

func networkName(address netip.Addr, protocol tcpip.TransportProtocolNumber) string {
	suffix := "6"
	if address.Is4() {
		suffix = "4"
	}

	if protocol == tcp.ProtocolNumber {
		return "tcp" + suffix
	}

	return "udp" + suffix
}

func destination(id gvstack.TransportEndpointID) netip.AddrPort {
	address, ok := netip.AddrFromSlice(id.LocalAddress.AsSlice())
	if !ok {
		return netip.AddrPort{}
	}

	return netip.AddrPortFrom(address.Unmap(), id.LocalPort)
}

type directFlowHandler struct {
	stack *Stack
}

func (h *directFlowHandler) HandleTCP(
	ctx context.Context,
	guest net.Conn,
	dst netip.AddrPort,
	reset func(),
) error {
	host, err := h.stack.dial(ctx, dst, tcp.ProtocolNumber)
	if err != nil {
		reset()
		return err
	}

	h.stack.proxyTCP(guest, host)

	return nil
}

func (h *directFlowHandler) HandleUDP(
	ctx context.Context,
	guest net.Conn,
	dst netip.AddrPort,
	reset func(),
) error {
	host, err := h.stack.dial(ctx, dst, udp.ProtocolNumber)
	if err != nil {
		reset()
		return err
	}

	h.stack.proxyUDP(guest, host)

	return nil
}

func (s *Stack) proxyTCP(guest, host net.Conn) {
	done := make(chan struct{}, 2)
	go copyStream(host, guest, done)
	go copyStream(guest, host, done)

	completed := 0
	cancel := s.ctx.Done()

	for completed != 2 {
		select {
		case <-done:
			completed++
		case <-cancel:
			_ = guest.Close()
			_ = host.Close()
			cancel = nil
		}
	}

	_ = guest.Close()
	_ = host.Close()
}

func copyStream(destination, source net.Conn, done chan<- struct{}) {
	_, _ = io.Copy(destination, source)
	if closeWriter, ok := destination.(interface{ CloseWrite() error }); ok {
		_ = closeWriter.CloseWrite()
	}

	done <- struct{}{}
}

func (s *Stack) proxyUDP(guest, host net.Conn) {
	resetReadDeadlines(guest, host, s.udpIdleTimeout)

	done := make(chan struct{}, 2)
	go copyDatagrams(host, guest, func() {
		resetReadDeadlines(guest, host, s.udpIdleTimeout)
	}, done)
	go copyDatagrams(guest, host, func() {
		resetReadDeadlines(guest, host, s.udpIdleTimeout)
	}, done)

	completed := 0

	select {
	case <-done:
		completed++
	case <-s.ctx.Done():
	}

	_ = guest.Close()
	_ = host.Close()

	for completed != 2 {
		<-done

		completed++
	}
}

func copyDatagrams(destination, source net.Conn, activity func(), done chan<- struct{}) {
	defer func() {
		done <- struct{}{}
	}()

	buf := make([]byte, maxDNSMessageSize)
	for {
		n, err := source.Read(buf)
		if err != nil {
			return
		}

		activity()

		written, err := destination.Write(buf[:n])
		if err != nil || written != n {
			return
		}
	}
}

func resetReadDeadlines(first, second net.Conn, idle time.Duration) {
	deadline := time.Now().Add(idle)
	_ = first.SetReadDeadline(deadline)
	_ = second.SetReadDeadline(deadline)
}

func (s *Stack) serveTCPDNS(conn net.Conn, id gvstack.TransportEndpointID, release func()) {
	defer func() {
		_ = conn.Close()

		if release != nil {
			release()
		}
	}()

	for {
		var sizeBytes [2]byte
		if _, err := io.ReadFull(conn, sizeBytes[:1]); err != nil {
			return
		}

		if release == nil {
			release = s.acquireActivity("dns_queries")
			if release == nil {
				return
			}
		}

		if _, err := io.ReadFull(conn, sizeBytes[1:]); err != nil {
			return
		}

		size := int(binary.BigEndian.Uint16(sizeBytes[:]))
		if size == 0 {
			return
		}

		query := make([]byte, size)
		if _, err := io.ReadFull(conn, query); err != nil {
			return
		}

		response, err := s.resolve("tcp", id, query)
		if err != nil || len(response) == 0 || len(response) > maxDNSMessageSize {
			return
		}

		responseSize := uint16(len(response)) //nolint:gosec // The length was bounded by maxDNSMessageSize.
		binary.BigEndian.PutUint16(sizeBytes[:], responseSize)

		if err := writeFull(conn, sizeBytes[:]); err != nil {
			return
		}

		if err := writeFull(conn, response); err != nil {
			return
		}

		release()
		release = nil
	}
}

func (s *Stack) serveUDPDNS(conn net.Conn, id gvstack.TransportEndpointID, release func()) {
	defer func() {
		_ = conn.Close()

		if release != nil {
			release()
		}
	}()

	buf := make([]byte, maxDNSMessageSize)

	for {
		if err := conn.SetReadDeadline(time.Now().Add(s.udpIdleTimeout)); err != nil {
			return
		}

		n, err := conn.Read(buf)
		if err != nil {
			return
		}

		if release == nil {
			release = s.acquireActivity("dns_queries")
			if release == nil {
				return
			}
		}

		response, err := s.resolve("udp", id, buf[:n])
		if err != nil || len(response) == 0 || len(response) > maxDNSMessageSize {
			return
		}

		written, err := conn.Write(response)
		if err != nil || written != len(response) {
			return
		}

		release()
		release = nil
	}
}

func (s *Stack) resolve(transport string, id gvstack.TransportEndpointID, message []byte) ([]byte, error) {
	destination, ok := netip.AddrFromSlice(id.LocalAddress.AsSlice())
	if !ok {
		return nil, errors.New("invalid DNS destination")
	}

	query := DNSQuery{
		Transport:   transport,
		Destination: netip.AddrPortFrom(destination.Unmap(), id.LocalPort),
		Message:     append([]byte(nil), message...),
	}

	ctx, cancel := context.WithTimeout(s.ctx, s.resolverTimeout)
	defer cancel()

	var (
		response   []byte
		resolveErr error
	)

	ran := s.link.WithActive(func() {
		s.stats.dnsQueries.Add(1)
		response, resolveErr = s.resolver.Resolve(ctx, query)
	})
	if !ran {
		return nil, link.ErrInvalidState
	}

	if resolveErr != nil {
		s.stats.dnsErrors.Add(1)
		return nil, fmt.Errorf("resolve intercepted DNS query: %w", resolveErr)
	}

	return response, nil
}

func writeFull(writer io.Writer, data []byte) error {
	for len(data) != 0 {
		n, err := writer.Write(data)
		if err != nil {
			return fmt.Errorf("write full buffer: %w", err)
		}

		if n == 0 {
			return io.ErrShortWrite
		}

		data = data[n:]
	}

	return nil
}

func addressFromNetip(address netip.Addr) tcpip.Address {
	if address.Is4() {
		return tcpip.AddrFrom4(address.As4())
	}

	return tcpip.AddrFrom16(address.As16())
}

type stackStats struct {
	dialAttempts atomic.Uint64
	dialErrors   atomic.Uint64
	dnsQueries   atomic.Uint64
	dnsErrors    atomic.Uint64
	tcpFlows     atomic.Uint64
	udpFlows     atomic.Uint64
}

func (s *stackStats) snapshot() Stats {
	return Stats{
		DialAttempts: s.dialAttempts.Load(),
		DialErrors:   s.dialErrors.Load(),
		DNSQueries:   s.dnsQueries.Load(),
		DNSErrors:    s.dnsErrors.Load(),
		TCPFlows:     s.tcpFlows.Load(),
		UDPFlows:     s.udpFlows.Load(),
	}
}
