// Package stack mediates one VM's Ethernet traffic through host sockets.
package stack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"

	"github.com/albertsko/sbxr/internal/host/network"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)

var (
	gateway  = netip.MustParseAddr("192.168.127.1")
	guest    = netip.MustParseAddr("192.168.127.2")
	gateway6 = netip.MustParseAddr("fd42:7362:7872::1")
	guest6   = netip.MustParseAddr("fd42:7362:7872::2")
)

// Policy is scoped to one VM and must support concurrent calls. DNS receives
// wire messages without TCP length prefixes, including queries to other IPs.
type Policy interface {
	Allow(ip netip.Addr) bool
	DNS(ctx context.Context, packet []byte) ([]byte, error)
}

type server struct {
	ctx       context.Context
	policy    Policy
	net       *stack.Stack
	slots     chan struct{}
	listeners []io.Closer
}

func (s *server) acquire() bool {
	if s.ctx.Err() != nil {
		return false
	}

	select {
	case s.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *server) release() { <-s.slots }

// Serve takes ownership of link. Only policies implementing Published() []string
// can open host listeners. All other connections must originate in the VM.
// Optional Ready() runs after all listeners bind. An optional
// HTTPS(context.Context, net.Conn, netip.AddrPort) handles allowed TCP port
// 443 connections instead of a direct dial. Serve closes the connection on return.
func Serve(ctx context.Context, link *network.Ethernet, policy Policy) error {
	if link == nil || policy == nil {
		return errors.New("missing Ethernet link or network policy")
	}
	defer closeConn(link)

	nic := channel.New(256, 1500, "\x02\x00\x00\x00\x7f\x01")
	defer nic.Close()

	n, err := newStack(nic, gateway, gateway6)
	if err != nil {
		return err
	}
	defer n.Destroy()
	// Terminate non-local flows here, never route raw packets to the host.
	if e := n.SetPromiscuousMode(1, true); e != nil {
		return fmt.Errorf("accept guest destinations: %s", e)
	}

	if e := n.SetSpoofing(1, true); e != nil {
		return fmt.Errorf("enable proxy replies: %s", e)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	s := &server{ctx: ctx, net: n, policy: policy, slots: make(chan struct{}, 512), listeners: nil}
	n.SetTransportProtocolHandler(tcp.ProtocolNumber, tcp.NewForwarder(n, 0, 128, s.tcp).HandlePacket)
	n.SetTransportProtocolHandler(udp.ProtocolNumber, udp.NewForwarder(n, s.udp).HandlePacket)

	stop := context.AfterFunc(ctx, func() { closeConn(link) })
	defer stop()
	defer func() {
		cancel(nil)

		for _, listener := range s.listeners {
			closeConn(listener)
		}
	}()

	if p, ok := policy.(interface{ Published() []string }); ok {
		if err := s.publish(p.Published(), cancel); err != nil {
			return err
		}
	}

	if p, ok := policy.(interface{ Ready() }); ok {
		p.Ready()
	}

	return exchange(ctx, cancel, link, nic)
}

func exchange(ctx context.Context, cancel context.CancelCauseFunc, link *network.Ethernet, nic *channel.Endpoint) error {
	done := make(chan struct{})
	go func() {
		defer close(done)

		for {
			pkt := nic.ReadContext(ctx)
			if pkt == nil {
				return
			}

			view := pkt.ToView()
			pkt.DecRef()

			err := link.WriteFrame(view.AsSlice())
			view.Release()

			if err != nil {
				cancel(err)
				return
			}
		}
	}()

	for {
		frame, err := link.ReadFrame()
		if err != nil {
			cancel(err)
			<-done

			return fmt.Errorf("serve Ethernet: %w", context.Cause(ctx))
		}

		eth := header.Ethernet(frame)
		switch eth.Type() {
		case ipv4.ProtocolNumber:
			ip := header.IPv4(frame[header.EthernetMinimumSize:])
			if len(ip) < header.IPv4MinimumSize || ip.SourceAddress() != guest {
				continue
			}

			if proto := ip.TransportProtocol(); proto != tcp.ProtocolNumber && proto != udp.ProtocolNumber {
				continue
			}
		case ipv6.ProtocolNumber:
			if !guestIPv6(frame[header.EthernetMinimumSize:]) {
				continue
			}
		case arp.ProtocolNumber:
		default:
			continue
		}

		var options stack.PacketBufferOptions

		options.Payload = buffer.MakeWithData(frame)
		pkt := stack.NewPacketBuffer(options)
		nic.InjectInbound(eth.Type(), pkt)
		pkt.DecRef()
	}
}

func guestIPv6(ip header.IPv6) bool {
	if len(ip) < header.IPv6MinimumSize {
		return false
	}

	src := ip.SourceAddress()
	payload := ip[header.IPv6MinimumSize:]

	// Only permit a fragment header between IPv6 and TCP or UDP.
	proto := tcpip.TransportProtocolNumber(ip.NextHeader())
	if proto == header.ICMPv6ProtocolNumber {
		return neighborDiscovery(src, header.ICMPv6(payload))
	}

	if src != guest6 || ip.DestinationAddress().Is4In6() {
		return false
	}

	if proto == tcpip.TransportProtocolNumber(header.IPv6FragmentExtHdrIdentifier) {
		if len(payload) < header.IPv6FragmentHeaderSize {
			return false
		}

		proto = tcpip.TransportProtocolNumber(payload[0])
	}

	return proto == tcp.ProtocolNumber || proto == udp.ProtocolNumber
}

// Only resolve the static peers. Do not accept router advertisements or
// redirects from the VM. Netstack validates the NDP checksum and hop limit.
func neighborDiscovery(src netip.Addr, msg header.ICMPv6) bool {
	if len(msg) < header.ICMPv6MinimumSize || src.Is4In6() || (src != guest6 && !src.IsLinkLocalUnicast()) {
		return false
	}

	if msg.Type() == header.ICMPv6NeighborSolicit {
		return len(msg) >= header.ICMPv6NeighborSolicitMinimumSize &&
			header.NDPNeighborSolicit(msg.MessageBody()).TargetAddress() == gateway6
	}

	return msg.Type() == header.ICMPv6NeighborAdvert && len(msg) >= header.ICMPv6NeighborAdvertMinimumSize &&
		header.NDPNeighborAdvert(msg.MessageBody()).TargetAddress() == guest6
}

func newStack(nic *channel.Endpoint, addr, addr6 netip.Addr) (*stack.Stack, error) {
	var options stack.Options

	options.NetworkProtocols = []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol, ipv6.NewProtocol}
	options.TransportProtocols = []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol}

	n := stack.New(options)
	if e := n.CreateNIC(1, ethernet.NewWithNetworkMTU(nic)); e != nil {
		n.Destroy()
		return nil, fmt.Errorf("create Ethernet NIC: %s", e)
	}

	addresses := []tcpip.ProtocolAddress{
		{Protocol: ipv4.ProtocolNumber, AddressWithPrefix: netip.PrefixFrom(addr, 24)},
		{Protocol: ipv6.ProtocolNumber, AddressWithPrefix: netip.PrefixFrom(addr6, 64)},
	}
	for _, address := range addresses {
		if e := n.AddProtocolAddress(1, address, stack.AddressProperties{}); e != nil {
			n.Destroy()
			return nil, fmt.Errorf("assign %s: %s", address.AddressWithPrefix, e)
		}
	}

	var route, route6 tcpip.Route

	route.Destination = netip.MustParsePrefix("0.0.0.0/0")
	route.NIC = 1
	route6.Destination = netip.MustParsePrefix("::/0")
	route6.NIC = 1
	n.SetRouteTable([]tcpip.Route{route, route6})

	return n, nil
}
