package network

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"syscall"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"

	"github.com/albertsko/sbxr/internal/vm"
)

const (
	publishLoopback4 = "127.0.0.1"
	wildcardIPv4     = "0.0.0.0"
	publishLoopback6 = "::1"
)

func TestPublishRollsBackOnBindConflict(t *testing.T) {
	t.Parallel()

	for _, protocol := range []string{tcpNetwork, udpTransport} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()
			first, releaseFirst := reservePort(t, protocol, publishLoopback4)

			occupied, releaseOccupied := reservePort(t, protocol, publishLoopback4)
			defer releaseOccupied()

			releaseFirst()

			r := new(Runtime)
			if err := r.Publish(t.Context(), []vm.Port{first, occupied}); err == nil {
				t.Fatal("conflicting publish succeeded")
			}

			_, release := bindPort(t, first)
			release()

			if protocol == tcpNetwork {
				conn, err := (&net.Dialer{}).DialContext(t.Context(), protocol, portAddress(occupied))
				if err != nil {
					t.Fatalf("occupied listener stopped: %v", err)
				}

				conn.Close()
			} else {
				conn, err := net.ListenUDP(
					udpTransport,
					net.UDPAddrFromAddrPort(netip.MustParseAddrPort(portAddress(occupied))),
				)
				if err == nil {
					conn.Close()
					t.Fatal("occupied UDP socket was released")
				}
			}
		})
	}
}

func reservePort(t *testing.T, protocol, address string) (vm.Port, func()) {
	t.Helper()
	return bindPort(t, vm.Port{HostAddr: address, Proto: protocol, GuestPort: 19100})
}

func bindPort(t *testing.T, p vm.Port) (vm.Port, func()) {
	t.Helper()

	if p.Proto == udpTransport {
		conn, err := (&net.ListenConfig{}).ListenPacket(t.Context(), udpTransport, portAddress(p))
		if err != nil {
			t.Fatal(err)
		}

		p.HostPort = uint16(conn.LocalAddr().(*net.UDPAddr).Port)

		return p, func() { conn.Close() }
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), tcpNetwork, portAddress(p))
	if err != nil {
		t.Fatal(err)
	}

	p.HostPort = uint16(listener.Addr().(*net.TCPAddr).Port)

	return p, func() { listener.Close() }
}

func TestPublishCompleteSet(t *testing.T) {
	t.Parallel()

	for _, address := range []string{publishLoopback4, publishLoopback6} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			p, release := reserveDualPort(t, address)
			release()

			other := p
			other.Proto = udpTransport

			r := publishRuntime(t)
			if err := r.Publish(t.Context(), []vm.Port{p, other}); err != nil {
				t.Fatal(err)
			}

			conn, err := (&net.Dialer{}).DialContext(t.Context(), tcpNetwork, portAddress(p))
			if err != nil {
				t.Fatalf("published TCP unavailable: %v", err)
			}

			conn.Close()
			r.Close()
			r.Close()

			_, release = bindPort(t, p)
			release()
			_, release = bindPort(t, other)
			release()
		})
	}
}

func TestPublishInvalidSet(t *testing.T) {
	t.Parallel()

	for _, bad := range []vm.Port{
		{HostPort: 80, GuestPort: 80, Proto: "sctp"},
		{HostPort: 0, GuestPort: 80},
		{HostPort: 80, GuestPort: 0},
		{HostAddr: "localhost", HostPort: 80, GuestPort: 80},
	} {
		p, release := reservePort(t, tcpNetwork, publishLoopback4)
		release()

		r := publishRuntime(t)
		if err := r.Publish(t.Context(), []vm.Port{p, bad}); err == nil {
			t.Fatalf("accepted %+v", bad)
		}

		_, release = bindPort(t, p)
		release()
	}

	p, release := reservePort(t, tcpNetwork, publishLoopback4)
	release()

	alias := p
	alias.HostAddr, alias.Proto = "", ""

	r := publishRuntime(t)
	if err := r.Publish(t.Context(), []vm.Port{p, alias}); err == nil {
		t.Fatal("duplicate effective bind accepted")
	}

	_, release = bindPort(t, p)
	release()
}

func publishRuntime(t *testing.T) *Runtime {
	t.Helper()

	r, err := New(t.Context(), vm.Egress{Mode: noneMode}, vm.DNS{Mode: routeCloudflare}, CredentialOptions{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(r.Close)

	return r
}

func TestPublishTCPHalfClose(t *testing.T) {
	t.Parallel()
	f, r := relayRuntime(t)

	listener, err := gonet.ListenTCP(
		f.guest,
		tcpip.FullAddress{NIC: 1, Addr: addressFromNetip(GuestIPv4), Port: 19100},
		ipv4.ProtocolNumber,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	done := make(chan error, 1)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()

		conn.SetDeadline(time.Now().Add(testTimeout))

		request, err := io.ReadAll(conn)
		if err == nil && string(request) != "request" {
			err = fmt.Errorf("request = %q", request)
		}

		if err == nil {
			_, err = conn.Write([]byte("complete response after EOF"))
		}

		done <- err
	}()

	p, release := reservePort(t, tcpNetwork, publishLoopback4)
	release()

	address := portAddress(p)

	p.HostAddr, p.Proto = "", ""
	if err := r.Publish(t.Context(), []vm.Port{p}); err != nil {
		t.Fatal(err)
	}

	conn, err := (&net.Dialer{}).DialContext(t.Context(), tcpNetwork, address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	conn.SetDeadline(time.Now().Add(testTimeout))

	if _, err := conn.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}

	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}

	response, err := io.ReadAll(conn)
	if err != nil || string(response) != "complete response after EOF" {
		t.Fatalf("response %q: %v", response, err)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPublishUDPDatagramsAndPeers(t *testing.T) {
	t.Parallel()
	f, r := relayRuntime(t)

	server, err := gonet.DialUDP(
		f.guest,
		&tcpip.FullAddress{NIC: 1, Addr: addressFromNetip(GuestIPv4), Port: 19100},
		nil,
		ipv4.ProtocolNumber,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	p, release := reservePort(t, udpTransport, publishLoopback4)
	release()

	if err := r.Publish(t.Context(), []vm.Port{p}); err != nil {
		t.Fatal(err)
	}

	peers := make([]net.Conn, 0, 2)

	for range 2 {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), udpTransport, portAddress(p))
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { conn.Close() })

		conn.SetDeadline(time.Now().Add(testTimeout))
		peers = append(peers, conn)
	}

	server.SetDeadline(time.Now().Add(testTimeout))

	for _, payload := range [][]byte{[]byte("first"), {}, bytes.Repeat([]byte("z"), 8000), []byte("last")} {
		for i, peer := range peers {
			request := append(bytes.Clone(payload), byte(i))
			if len(payload) == 0 {
				request = nil
			}

			if _, err := peer.Write(request); err != nil {
				t.Fatal(err)
			}
		}
		// Read both before replying in reverse order, exposing accidental shared guest sockets.
		addresses := make([]net.Addr, 2)

		requests := make([][]byte, 2)
		for i := range 2 {
			data := make([]byte, 65535)

			n, address, err := server.ReadFrom(data)
			if err != nil {
				t.Fatal(err)
			}

			addresses[i], requests[i] = address, data[:n]
		}

		if addresses[0].String() == addresses[1].String() {
			t.Fatal("two peers share a guest connection")
		}

		for i := 1; i >= 0; i-- {
			if _, err := server.WriteTo(requests[i], addresses[i]); err != nil {
				t.Fatal(err)
			}
		}

		for i, peer := range peers {
			want := append(bytes.Clone(payload), byte(i))
			if len(payload) == 0 {
				want = nil
			}

			data := make([]byte, 65535)

			n, err := peer.Read(data)
			if err != nil || !bytes.Equal(data[:n], want) {
				t.Fatalf("peer %d got %d bytes: %v", i, n, err)
			}
		}
	}
}

func relayRuntime(t *testing.T) (*fixture, *Runtime) {
	t.Helper()
	dns := startDNSServer(t)
	f := newFixture(t, nil, dns.resolver())
	r := publishRuntime(t)
	r.stack.Close()
	r.link.Close()
	r.Guest.Close()
	r.stack, r.link, r.Guest = f.host, f.hostLink, f.guestFile

	return f, r
}

func TestPublishUDPIdleExpiry(t *testing.T) {
	t.Parallel()
	f, r := relayRuntime(t)
	f.host.udpIdleTimeout = 30 * time.Millisecond

	server, err := gonet.DialUDP(
		f.guest,
		&tcpip.FullAddress{NIC: 1, Addr: addressFromNetip(GuestIPv4), Port: 19100},
		nil,
		ipv4.ProtocolNumber,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	server.SetDeadline(time.Now().Add(testTimeout))

	p, release := reservePort(t, udpTransport, publishLoopback4)
	release()

	if err := r.Publish(t.Context(), []vm.Port{p}); err != nil {
		t.Fatal(err)
	}

	peer, err := (&net.Dialer{}).DialContext(t.Context(), udpTransport, portAddress(p))
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()

	peer.Write([]byte("before"))

	data := make([]byte, 32)

	_, before, err := server.ReadFrom(data)
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool {
		r.ports.mu.Lock()
		defer r.ports.mu.Unlock()

		return len(r.ports.sockets) == 1
	})
	peer.Write([]byte("after"))

	n, after, err := server.ReadFrom(data)
	if err != nil || string(data[:n]) != "after" {
		t.Fatalf("after expiry: %q %v", data[:n], err)
	}

	if before.String() == after.String() {
		t.Fatal("expired guest session reused")
	}
}

func TestPublishStopJoinsSilentRelays(t *testing.T) {
	t.Parallel()

	for range 10 {
		f, r := relayRuntime(t)

		listener, err := gonet.ListenTCP(
			f.guest,
			tcpip.FullAddress{NIC: 1, Addr: addressFromNetip(GuestIPv4), Port: 19100},
			ipv4.ProtocolNumber,
		)
		if err != nil {
			t.Fatal(err)
		}

		silent, err := gonet.DialUDP(f.guest,
			&tcpip.FullAddress{NIC: 1, Addr: addressFromNetip(GuestIPv4), Port: 19100}, nil, ipv4.ProtocolNumber)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { silent.Close() })

		if err := silent.SetReadDeadline(time.Now().Add(testTimeout)); err != nil {
			t.Fatal(err)
		}

		p, release := reserveDualPort(t, publishLoopback4)
		release()

		udp := p

		udp.Proto = udpTransport
		if err := r.Publish(t.Context(), []vm.Port{p, udp}); err != nil {
			t.Fatal(err)
		}

		conn, err := (&net.Dialer{}).DialContext(t.Context(), tcpNetwork, portAddress(p))
		if err != nil {
			t.Fatal(err)
		}

		guest, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}

		peer, err := (&net.Dialer{}).DialContext(t.Context(), udpTransport, portAddress(udp))
		if err != nil {
			t.Fatal(err)
		}

		if _, err := peer.Write([]byte("silent")); err != nil {
			t.Fatal(err)
		}

		marker := make([]byte, 32)

		n, _, err := silent.ReadFrom(marker)
		if err != nil || string(marker[:n]) != "silent" {
			t.Fatalf("guest marker %q: %v", marker[:n], err)
		}

		done := make(chan struct{})

		go func() { r.Close(); r.Close(); close(done) }()

		select {
		case <-done:
		case <-time.After(testTimeout):
			t.Fatal("stop did not join silent relays")
		}

		conn.Close()
		guest.Close()
		peer.Close()
		listener.Close()
		silent.Close()

		_, release = bindPort(t, p)
		release()
		_, release = bindPort(t, udp)
		release()
	}
}

func TestPublishCancelDuringDial(t *testing.T) {
	t.Parallel()

	for range 10 {
		r := publishRuntime(t)
		p, release := reservePort(t, tcpNetwork, publishLoopback4)
		release()

		ctx, cancel := context.WithCancel(t.Context())
		if err := r.Publish(ctx, []vm.Port{p}); err != nil {
			t.Fatal(err)
		}

		conn, err := (&net.Dialer{}).DialContext(t.Context(), tcpNetwork, portAddress(p))
		if err != nil {
			t.Fatal(err)
		}

		cancel()

		done := make(chan struct{})

		go func() { r.Close(); close(done) }()

		select {
		case <-done:
		case <-time.After(testTimeout):
			t.Fatal("stop blocked during guest dial")
		}

		conn.Close()

		_, release = bindPort(t, p)
		release()

		if err := r.Publish(t.Context(), []vm.Port{p}); err == nil {
			t.Fatal("closed Runtime published again")
		}
	}
}

func TestPublishIPv4WildcardKeepsIPv6Separate(t *testing.T) {
	t.Parallel()

	for _, protocol := range []string{tcpNetwork, udpTransport} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			ipv6, port := listenIPv6Wildcard(t, protocol)
			defer ipv6.Close()

			p, release := reservePort(t, protocol, publishLoopback4)
			release()

			p.HostAddr, p.HostPort = wildcardIPv4, port

			r := publishRuntime(t)
			if err := r.Publish(t.Context(), []vm.Port{p}); err != nil {
				t.Fatalf("IPv4 wildcard conflicts with IPv6-only listener: %v", err)
			}
		})
	}
}

// listenIPv6Wildcard holds an IPv6-only wildcard socket on an ephemeral port.
// Go sets IPV6_V6ONLY for tcp6 and udp6, so an IPv4 publish on the same port
// succeeds only when it does not open a dual-stack socket.
func listenIPv6Wildcard(t *testing.T, protocol string) (io.Closer, uint16) {
	t.Helper()

	listener, address, err := listenIPv6(t.Context(), protocol)
	if errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL) {
		t.Skipf("IPv6 unavailable: %v", err)
	}

	if err != nil {
		t.Fatal(err)
	}

	addrPort, err := netip.ParseAddrPort(address.String())
	if err != nil {
		t.Fatal(err)
	}

	return listener, addrPort.Port()
}

func listenIPv6(ctx context.Context, protocol string) (io.Closer, net.Addr, error) {
	if protocol == udpTransport {
		conn, err := (&net.ListenConfig{}).ListenPacket(ctx, "udp6", "[::]:0")
		if err != nil {
			return nil, nil, fmt.Errorf("listen udp6: %w", err)
		}

		return conn, conn.LocalAddr(), nil
	}

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp6", "[::]:0")
	if err != nil {
		return nil, nil, fmt.Errorf("listen tcp6: %w", err)
	}

	return ln, ln.Addr(), nil
}

func reserveDualPort(t *testing.T, address string) (vm.Port, func()) {
	t.Helper()

	for range 100 {
		port, releaseTCP := reservePort(t, tcpNetwork, address)

		udp, err := (&net.ListenConfig{}).ListenPacket(t.Context(), udpTransport, portAddress(port))
		if err != nil {
			releaseTCP()
			continue
		}

		release := func() { releaseTCP(); udp.Close() }
		t.Cleanup(release)

		return port, release
	}

	t.Fatal("could not reserve a port available for both TCP and UDP")

	return vm.Port{}, nil
}
