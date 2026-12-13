package stack

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

const (
	idle    = time.Minute
	timeout = 15 * time.Second
)

func (s *server) allowed(dst netip.AddrPort) bool {
	ip := dst.Addr()

	if dst.Port() == 0 || !ip.IsGlobalUnicast() || ip.Is4In6() || ip.Zone() != "" {
		return false
	}

	if ip.Is4() {
		return safeIPv4(ip) && s.policy.Allow(ip)
	}

	// A host NAT64 route must not expose excluded IPv4 destinations.
	if netip.MustParsePrefix("64:ff9b::/96").Contains(ip) {
		raw := ip.As16()
		if !safeIPv4(netip.AddrFrom4([4]byte(raw[12:]))) {
			return false
		}
	}

	return ip != gateway6 && ip != guest6 && ip != netip.MustParseAddr("fd00:ec2::254") &&
		ip != netip.MustParseAddr("fd20:ce::254") && s.policy.Allow(ip)
}

func safeIPv4(ip netip.Addr) bool {
	return ip.IsGlobalUnicast() && ip.As4()[0] != 0 && ip != gateway && ip != guest &&
		ip != netip.MustParseAddr("100.100.100.200")
}

func (s *server) tcp(r *tcp.ForwarderRequest) {
	dst := r.ID().Local
	if (dst.Port() != 53 && !s.allowed(dst)) || !s.acquire() {
		r.Complete(true)
		return
	}
	defer s.release()

	proxy, intercept := s.policy.(interface {
		HTTPS(context.Context, net.Conn, netip.AddrPort)
	})
	intercept = intercept && dst.Port() == 443

	// Refuse unreachable destinations before acknowledging the guest SYN.
	// Otherwise a dual-stack client can select IPv6 on an IPv4-only host.
	var remote net.Conn

	if dst.Port() != 53 && !intercept {
		var (
			d   net.Dialer
			err error
		)

		d.Timeout = timeout

		remote, err = d.DialContext(s.ctx, "tcp", dst.String())
		if err != nil {
			r.Complete(true)
			return
		}
		defer closeConn(remote)
	}

	var queue waiter.Queue

	ep, err := r.CreateEndpoint(&queue)
	r.Complete(err != nil)

	if err != nil {
		return
	}

	client := gonet.NewTCPConn(&queue, ep)
	defer closeConn(client)

	stop := context.AfterFunc(s.ctx, func() { closeConn(client) })
	defer stop()

	if dst.Port() == 53 {
		s.dns(client, true)
		return
	}

	if !s.allowed(dst) {
		return
	}

	if intercept {
		proxy.HTTPS(s.ctx, client, dst)
		return
	}

	if upstream, ok := remote.(*net.TCPConn); ok {
		bridge(s.ctx, client, upstream)
	}
}

func closeConn(c io.Closer) { _ = c.Close() }

type stream interface {
	net.Conn
	CloseWrite() error
}

func bridge(ctx context.Context, a, b stream) {
	stop := context.AfterFunc(ctx, func() {
		closeConn(a)
		closeConn(b)
	})
	defer stop()

	pump := func(dst, src stream) {
		if _, err := io.Copy(dst, src); err != nil {
			closeConn(dst)
			return
		}

		_ = dst.CloseWrite()
	}

	done := make(chan struct{})
	go func() {
		defer close(done)

		pump(a, b)
	}()

	pump(b, a)
	<-done
}

func (s *server) udp(r *udp.ForwarderRequest) bool {
	dst := r.ID().Local
	if (dst.Port() != 53 && !s.allowed(dst)) || !s.acquire() {
		return false
	}

	var queue waiter.Queue

	ep, err := r.CreateEndpoint(&queue)
	if err != nil {
		s.release()
		return false
	}

	go func() {
		defer s.release()

		client := gonet.NewUDPConn(&queue, ep)
		defer closeConn(client)

		stop := context.AfterFunc(s.ctx, func() { closeConn(client) })
		defer stop()

		if dst.Port() == 53 {
			s.dns(client, false)
			return
		}

		remote, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(dst))
		if err != nil {
			return
		}

		defer closeConn(remote)
		go func() {
			defer closeConn(client)

			datagrams(client, remote, nil)
		}()

		datagrams(remote, client, func() bool { return s.allowed(dst) })
	}()

	return true
}

func datagrams(dst, src net.Conn, allow func() bool) {
	buf := make([]byte, 65535)

	for {
		_ = src.SetReadDeadline(time.Now().Add(idle))

		n, err := src.Read(buf)
		if err != nil || allow != nil && !allow() {
			return
		}

		if _, err := dst.Write(buf[:n]); err != nil {
			return
		}
	}
}

func (s *server) dns(c net.Conn, framed bool) {
	buf := make([]byte, 65535)

	var length [2]byte

	for {
		_ = c.SetDeadline(time.Now().Add(idle))

		var (
			n   int
			err error
		)
		if framed {
			if _, err := io.ReadFull(c, length[:]); err != nil {
				return
			}

			n, err = io.ReadFull(c, buf[:binary.BigEndian.Uint16(length[:])])
		} else {
			n, err = c.Read(buf)
		}

		if err != nil || n < 12 {
			return
		}

		ctx, cancel := context.WithTimeout(s.ctx, timeout)
		reply, err := s.policy.DNS(ctx, buf[:n])

		cancel()

		if err != nil || len(reply) < 12 {
			return
		}

		size := len(reply)
		if size > 65535 {
			return
		}

		if framed {
			reply = append(binary.BigEndian.AppendUint16(nil, uint16(size)), reply...)
		}

		if _, err := c.Write(reply); err != nil {
			return
		}
	}
}
