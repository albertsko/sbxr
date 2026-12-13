package stack

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/network"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

type testPolicy struct {
	ports []string
	ready chan struct{}
}

func (p testPolicy) Published() []string { return p.ports }
func (p testPolicy) Ready()              { close(p.ready) }
func (testPolicy) Allow(ip netip.Addr) bool {
	return ip == netip.MustParseAddr("192.0.2.1") || ip == netip.MustParseAddr("2001:db8::1")
}

func (testPolicy) DNS(_ context.Context, packet []byte) ([]byte, error) {
	packet[2] |= 0x80
	return packet, nil
}

func (testPolicy) HTTPS(_ context.Context, c net.Conn, dst netip.AddrPort) {
	_, _ = io.WriteString(c, dst.String())
}

// Use a second netstack in place of the VM. Only the Unix socket pair carries
// guest Ethernet frames, including ARP and TCP handshakes.
func startGuest(t *testing.T, ports ...string) *stack.Stack {
	t.Helper()

	link, file, err := network.NewEthernet()
	if err != nil {
		t.Fatal(err)
	}

	wire, err := net.FileConn(file)
	closeConn(file)

	if err != nil {
		t.Fatal(err)
	}

	nic := channel.New(32, 1500, "\x02\x00\x00\x00\x7f\x02")

	n, err := newStack(nic, guest, guest6)
	if err != nil {
		t.Fatal(err)
	}

	n.SetRouteTable([]tcpip.Route{
		{Destination: netip.MustParsePrefix("192.168.127.0/24"), NIC: 1},
		{Destination: netip.MustParsePrefix("fd42:7362:7872::/64"), NIC: 1},
		{Destination: netip.MustParsePrefix("0.0.0.0/0"), Gateway: gateway, NIC: 1},
		{Destination: netip.MustParsePrefix("::/0"), Gateway: gateway6, NIC: 1},
	})

	ctx, cancel := context.WithCancel(t.Context())
	p := testPolicy{ports: ports, ready: make(chan struct{})}

	result := make(chan error, 1)
	go func() { result <- Serve(ctx, link, p) }()

	select {
	case <-p.ready:
	case err := <-result:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("stack not ready")
	}

	var workers sync.WaitGroup
	workers.Go(func() {
		var length [4]byte
		for {
			if _, err := io.ReadFull(wire, length[:]); err != nil {
				return
			}

			frame := make([]byte, binary.BigEndian.Uint32(length[:]))
			if _, err := io.ReadFull(wire, frame); err != nil {
				return
			}

			pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(frame)})
			nic.InjectInbound(0, pkt)
			pkt.DecRef()
		}
	})
	workers.Go(func() {
		for {
			pkt := nic.ReadContext(ctx)
			if pkt == nil {
				return
			}

			v := pkt.ToView()
			pkt.DecRef()

			data := append(binary.BigEndian.AppendUint32(nil, uint32(len(v.AsSlice()))), v.AsSlice()...)
			v.Release()

			if _, err := wire.Write(data); err != nil {
				return
			}
		}
	})
	t.Cleanup(func() {
		cancel()

		select {
		case <-result:
		case <-time.After(5 * time.Second):
			t.Error("stack did not stop")
		}

		closeConn(wire)
		workers.Wait()
		n.Destroy()
		nic.Close()
	})

	return n
}

func TestDNSAndHTTPS(t *testing.T) {
	t.Parallel()

	checkDNSAndHTTPS(t, ipv4.ProtocolNumber, gateway, "203.0.113.7", "192.0.2.1")
}

func TestIPv6DNSAndHTTPS(t *testing.T) {
	t.Parallel()

	checkDNSAndHTTPS(t, ipv6.ProtocolNumber, gateway6, "2001:db8::7", "2001:db8::1")
}

func checkDNSAndHTTPS(t *testing.T, proto tcpip.NetworkProtocolNumber, dns netip.Addr, denied, allowed string) {
	t.Helper()

	n := startGuest(t)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	dst := tcpip.FullAddress{Addr: dns, Port: 53}

	c, err := gonet.DialUDP(n, nil, &dst, proto)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(c)

	_ = c.SetDeadline(time.Now().Add(5 * time.Second))

	query := make([]byte, 12)
	if _, err := c.Write(query); err != nil {
		t.Fatal(err)
	}

	if size, err := c.Read(query); err != nil || size != 12 || query[2] != 128 {
		t.Fatalf("UDP DNS: %x %v", query, err)
	}

	dst.Addr = netip.MustParseAddr(denied)

	tcp, err := gonet.DialContextTCP(ctx, n, dst, proto)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(tcp)

	_ = tcp.SetDeadline(time.Now().Add(5 * time.Second))
	packet := make([]byte, 14)

	packet[1] = 12
	if _, err := tcp.Write(packet); err != nil {
		t.Fatal(err)
	}

	if _, err := io.ReadFull(tcp, packet); err != nil || packet[4] != 128 {
		t.Fatalf("TCP DNS: %x %v", packet, err)
	}

	dst.Port = 443
	if conn, err := gonet.DialContextTCP(ctx, n, dst, proto); err == nil {
		closeConn(conn)
		t.Fatal("denied address connected")
	}

	dst.Addr = netip.MustParseAddr(allowed)

	https, err := gonet.DialContextTCP(ctx, n, dst, proto)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(https)

	_ = https.SetDeadline(time.Now().Add(5 * time.Second))

	got, err := io.ReadAll(https)
	if err != nil || string(got) != netip.AddrPortFrom(dst.Addr, 443).String() {
		t.Fatalf("HTTPS: %s %v", got, err)
	}
}

type unrestricted struct{ testPolicy }

func (unrestricted) Allow(netip.Addr) bool { return true }

func TestExcludedDestinations(t *testing.T) {
	t.Parallel()

	s := server{policy: unrestricted{}}
	for _, raw := range []string{
		"0.0.0.0", "127.0.0.1", "192.168.127.1", "192.168.127.2", "169.254.169.254", "100.100.100.200",
		"::", "::1", "::ffff:127.0.0.1", "fe80::1", "ff02::1", "fd42:7362:7872::1", "fd42:7362:7872::2",
		"fd00:ec2::254", "fd20:ce::254", "64:ff9b::169.254.169.254", "64:ff9b::127.0.0.1",
	} {
		if s.allowed(netip.AddrPortFrom(netip.MustParseAddr(raw), 443)) {
			t.Errorf("allowed %s", raw)
		}
	}
}

func TestPublished(t *testing.T) {
	t.Parallel()

	addr := netip.MustParseAddr("127.0.0.1")

	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: addr.AsSlice()})
	if err != nil {
		t.Fatal(err)
	}

	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: addr.AsSlice()})
	if err != nil {
		t.Fatal(err)
	}

	hostTCP := tcp.Addr().(*net.TCPAddr)
	hostUDP := udp.LocalAddr().(*net.UDPAddr)

	closeConn(tcp)
	closeConn(udp)

	n := startGuest(t, hostTCP.String()+":8080", hostUDP.String()+":5353/udp")

	listener, err := gonet.ListenTCP(n, tcpip.FullAddress{Addr: guest, Port: 8080}, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}

	defer closeConn(listener)
	go func() {
		c, err := listener.Accept()
		if err != nil {
			return
		}
		defer closeConn(c)

		data, _ := io.ReadAll(c)
		_, _ = c.Write(append(data, '!'))
	}()

	client, err := net.DialTCP("tcp4", nil, hostTCP)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(client)

	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := client.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}

	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if b, err := io.ReadAll(client); err != nil || string(b) != "hello!" {
		t.Fatalf("TCP reply %q %v", b, err)
	}

	socket, err := gonet.DialUDP(n, &tcpip.FullAddress{Addr: guest, Port: 5353}, nil, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(socket)

	_ = socket.SetDeadline(time.Now().Add(5 * time.Second))

	var clients [2]*net.UDPConn
	for i := range clients {
		c, err := net.DialUDP("udp4", nil, hostUDP)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { closeConn(c) })

		clients[i] = c

		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Write([]byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}

	for range clients {
		var b [1]byte

		_, src, err := socket.ReadFrom(b[:])
		if err != nil {
			t.Fatal(err)
		}

		if _, err := socket.WriteTo(b[:], src); err != nil {
			t.Fatal(err)
		}
	}

	for i, c := range clients {
		var b [1]byte
		if _, err := c.Read(b[:]); err != nil || int(b[0]) != i {
			t.Fatalf("UDP client %d got %d: %v", i, b[0], err)
		}
	}
}

func TestPublishFailureReleasesListeners(t *testing.T) {
	t.Parallel()

	var config net.ListenConfig

	probe, err := config.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	addr := probe.Addr().String()
	closeConn(probe)

	link, file, err := network.NewEthernet()
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(file)

	p := testPolicy{ports: []string{addr + ":80", addr + ":81"}, ready: make(chan struct{})}
	if err := Serve(t.Context(), link, p); err == nil {
		t.Fatal("duplicate port accepted")
	}

	select {
	case <-p.ready:
		t.Fatal("reported ready after failed publish")
	default:
	}

	rebound, err := config.Listen(t.Context(), "tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}

	closeConn(rebound)
}
