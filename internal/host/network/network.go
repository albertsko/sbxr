// Package network connects one virtio-net device to a private userspace IP stack.
package network

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// Handler receives connections from one guest. It owns destination authorization.
type Handler func(context.Context, net.Conn, netip.AddrPort, string)

// Start returns a datagram file for libkrun. Cancel ctx to release the host stack.
func Start(ctx context.Context, handle Handler) (*os.File, error) {
	syscall.ForkLock.RLock()

	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err == nil {
		syscall.CloseOnExec(fds[0])
		syscall.CloseOnExec(fds[1])
	}

	syscall.ForkLock.RUnlock()

	if err != nil {
		return nil, fmt.Errorf("create network link: %w", err)
	}

	// Darwin's default datagram receive queue holds only a few Ethernet frames.
	for _, fd := range fds {
		for _, option := range []int{syscall.SO_SNDBUF, syscall.SO_RCVBUF} {
			if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, option, 256<<10); err != nil {
				_ = syscall.Close(fds[0])
				_ = syscall.Close(fds[1])

				return nil, fmt.Errorf("size network link buffers: %w", err)
			}
		}
	}

	host := os.NewFile(uintptr(fds[0]), "host-network")
	vm := os.NewFile(uintptr(fds[1]), "vm-network")
	c, err := net.FileConn(host)

	_ = host.Close()
	if err != nil {
		_ = vm.Close()
		return nil, fmt.Errorf("open network link: %w", err)
	}

	s := stack.New(stack.Options{NetworkProtocols: []stack.NetworkProtocolFactory{arp.NewProtocol, ipv4.NewProtocol, ipv6.NewProtocol}, TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol}})

	ep := channel.New(256, 1500, tcpip.LinkAddress("\x02\x00\x00\x00\x00\x01"))
	if err := configure(s, ep); err != nil {
		_ = vm.Close()
		_ = c.Close()

		s.Destroy()

		return nil, err
	}

	register(ctx, s, handle)
	go func() { <-ctx.Done(); _ = c.Close(); ep.Close(); s.Destroy() }()
	go func() {
		for {
			packet := ep.ReadContext(ctx)
			if packet == nil {
				return
			}

			view := packet.ToView()
			_, err := c.Write(view.AsSlice())
			view.Release()
			packet.DecRef()

			if err != nil {
				return
			}
		}
	}()
	go func() {
		frame := make([]byte, 65536)
		for {
			n, err := c.Read(frame)
			if err != nil {
				return
			}

			if n < 14 || n > 1518 {
				continue
			}

			packet := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(append([]byte(nil), frame[:n]...))})
			ep.InjectInbound(0, packet)
			packet.DecRef()
		}
	}()

	return vm, nil
}

func configure(s *stack.Stack, ep *channel.Endpoint) error {
	if e := s.CreateNIC(1, ethernet.New(ep)); e != nil {
		return fmt.Errorf("create guest network: %s", e)
	}

	for _, addr := range []string{"192.168.127.1/24", "fd12:7362:7872::1/64"} {
		p := netip.MustParsePrefix(addr)

		proto := ipv4.ProtocolNumber
		if p.Addr().Is6() {
			proto = ipv6.ProtocolNumber
		}

		a := tcpip.ProtocolAddress{Protocol: proto, AddressWithPrefix: tcpip.AddressWithPrefix{Address: tcpip.AddrFromSlice(p.Addr().AsSlice()), PrefixLen: p.Bits()}}
		if e := s.AddProtocolAddress(1, a, stack.AddressProperties{}); e != nil {
			return fmt.Errorf("assign gateway address: %s", e)
		}
	}

	if e := s.SetPromiscuousMode(1, true); e != nil {
		return fmt.Errorf("receive guest flows: %s", e)
	}

	if e := s.SetSpoofing(1, true); e != nil {
		return fmt.Errorf("return guest flows: %s", e)
	}

	s.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}, {Destination: header.IPv6EmptySubnet, NIC: 1}})

	return nil
}

func destination(id stack.TransportEndpointID) netip.AddrPort {
	a, ok := netip.AddrFromSlice(id.LocalAddress.AsSlice())
	if !ok {
		panic("invalid address from IP stack")
	}

	return netip.AddrPortFrom(a.Unmap(), id.LocalPort)
}

func register(ctx context.Context, s *stack.Stack, handle Handler) {
	budget := make(chan struct{}, 256)
	serve := func(conn net.Conn, id stack.TransportEndpointID, proto string) {
		defer func() { _ = conn.Close(); <-budget }()

		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stop()

		handle(ctx, conn, destination(id), proto)
	}

	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcp.NewForwarder(s, 0, 128, func(r *tcp.ForwarderRequest) {
		select {
		case budget <- struct{}{}:
		default:
			r.Complete(true)
			return
		}

		var w waiter.Queue

		id := r.ID()
		endpoint, e := r.CreateEndpoint(&w)
		r.Complete(e != nil)

		if e != nil {
			<-budget
			return
		}

		serve(gonet.NewTCPConn(&w, endpoint), id, "tcp")
	}).HandlePacket)
	s.SetTransportProtocolHandler(udp.ProtocolNumber, udp.NewForwarder(s, func(r *udp.ForwarderRequest) bool {
		select {
		case budget <- struct{}{}:
		default:
			return true
		}

		var w waiter.Queue

		endpoint, e := r.CreateEndpoint(&w)
		if e != nil {
			<-budget
			return true
		}

		go serve(gonet.NewUDPConn(&w, endpoint), r.ID(), "udp")

		return true
	}).HandlePacket)
}
