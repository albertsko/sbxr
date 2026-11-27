package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const tcpNetwork = "tcp"

var gatewayIPv4 = netip.MustParseAddr("192.168.127.1")

// Flow handles a virtio-net connection. Numeric traffic needs an IP grant.
// A synthetic DNS address binds ordinary HTTP clients to the requested domain.
func (g *Gateway) Flow(ctx context.Context, c net.Conn, dst netip.AddrPort, proto string) {
	if err := c.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return
	}

	if dst.Addr() == gatewayIPv4 && dst.Port() == 53 {
		g.dns(ctx, c, proto)
		return
	}

	name := dst.Addr().String()

	g.mu.Lock()
	mapped := g.names[dst.Addr()]
	g.mu.Unlock()

	if mapped != "" {
		name = mapped
	}

	p, err := loadPolicy(filepath.Join(g.dir, "egress.json"))
	if err != nil {
		return
	}

	ip, err := p.resolve(ctx, name)
	if err != nil {
		g.audit.Printf("deny destination=%q port=%d protocol=%s", name, dst.Port(), proto)
		return
	}

	address := net.JoinHostPort(ip.String(), strconv.Itoa(int(dst.Port())))

	_, addressGrant := match(p.Allow, name, ip)
	if mapped != "" && proto == tcpNetwork && (dst.Port() == 80 || dst.Port() == 443) {
		g.audit.Printf("allow destination=%q ip=%s port=%d", name, ip, dst.Port())
		g.directHTTP(ctx, c, name, address, dst.Port(), p)

		return
	}

	if !addressGrant {
		g.audit.Printf("deny unclassified destination=%q port=%d protocol=%s", name, dst.Port(), proto)
		return
	}

	g.audit.Printf("allow destination=%q ip=%s port=%d protocol=%s", name, ip, dst.Port(), proto)

	d := net.Dialer{Timeout: 10 * time.Second}

	out, err := d.DialContext(ctx, proto, address)
	if err != nil {
		return
	}

	defer func() { _ = out.Close() }()

	if proto == "udp" {
		relayDatagrams(c, out)
		return
	}

	if err := c.SetDeadline(time.Time{}); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(out, c)
		if tcp, ok := out.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}()

	_, _ = io.Copy(c, out)
}

func relayDatagrams(c, out net.Conn) {
	copyPackets := func(dst, src net.Conn) {
		defer func() { _ = src.Close(); _ = dst.Close() }()

		buf := make([]byte, 65535)
		for {
			n, err := src.Read(buf)
			if err != nil {
				return
			}

			until := time.Now().Add(30 * time.Second)
			if err := src.SetDeadline(until); err != nil {
				return
			}

			if err := dst.SetDeadline(until); err != nil {
				return
			}

			if _, err := dst.Write(buf[:n]); err != nil {
				return
			}
		}
	}

	if err := out.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return
	}
	go copyPackets(out, c)

	copyPackets(c, out)
}

func (g *Gateway) directHTTP(ctx context.Context, c net.Conn, name, address string, port uint16, p policy) {
	url := &url.URL{Scheme: "http", Host: name}
	if port == 443 {
		cert, err := leaf(g.ca, name)
		if err != nil {
			return
		}

		tc := tls.Server(c, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}})
		if err := tc.HandshakeContext(ctx); err != nil {
			return
		}

		defer func() { _ = tc.CloseWrite() }()

		c = tc
		url.Scheme = "https"
	}

	limited := &io.LimitedReader{R: c, N: 64 << 10}

	req, err := http.ReadRequest(bufio.NewReader(limited))
	if err != nil {
		return
	}

	if req.Method == http.MethodConnect || req.URL.IsAbs() || !strings.EqualFold(req.Host, name) && !strings.EqualFold(req.Host, net.JoinHostPort(name, strconv.Itoa(int(port)))) {
		return
	}

	limited.N = 1<<63 - 1

	if err := c.SetDeadline(time.Now().Add(15 * time.Minute)); err != nil {
		return
	}

	g.forward(&response{conn: c, header: make(http.Header), sent: false}, req.WithContext(ctx), url, address, p, port == 443)
}

func (g *Gateway) dns(ctx context.Context, c net.Conn, proto string) {
	buf := make([]byte, 65535)

	var (
		n   int
		err error
	)
	if proto == tcpNetwork {
		if _, err = io.ReadFull(c, buf[:2]); err != nil {
			return
		}

		n, err = io.ReadFull(c, buf[:binary.BigEndian.Uint16(buf[:2])])
	} else {
		n, err = c.Read(buf)
	}

	if err != nil {
		return
	}

	var request dnsmessage.Message
	if err := request.Unpack(buf[:n]); err != nil || request.Response || len(request.Questions) != 1 {
		return
	}

	q := request.Questions[0]
	name := strings.ToLower(strings.TrimSuffix(q.Name.String(), "."))
	answer := dnsmessage.Message{ID: request.ID, Response: true, RecursionAvailable: true, RecursionDesired: request.RecursionDesired, Questions: request.Questions}

	if q.Type == dnsmessage.TypeA && q.Class == dnsmessage.ClassINET && validDomain(name) {
		p, e := loadPolicy(filepath.Join(g.dir, "egress.json"))
		if e == nil {
			_, e = p.resolve(ctx, name)
		}

		if e != nil {
			g.audit.Printf("deny DNS destination=%q", name)

			answer.RCode = dnsmessage.RCodeRefused
		} else {
			ip, e := g.alias(name)
			if e != nil {
				return
			}

			answer.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class, TTL: 30}, Body: &dnsmessage.AResource{A: ip.As4()}}}
		}
	}

	data, err := answer.Pack()
	if err != nil || len(data) > 65535 {
		return
	}

	if proto == tcpNetwork {
		var size [2]byte
		binary.BigEndian.PutUint16(size[:], uint16(len(data))) //nolint:gosec // DNS response length was checked above.

		if _, err := c.Write(size[:]); err != nil {
			return
		}
	}

	_, _ = c.Write(data)
}

func (g *Gateway) alias(name string) (netip.Addr, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if ip, ok := g.addresses[name]; ok {
		return ip, nil
	}

	id := len(g.names) + 1
	if id > 65534 {
		return netip.Addr{}, fmt.Errorf("DNS address pool exhausted")
	}

	ip := netip.AddrFrom4([4]byte{198, 18, byte(id >> 8), byte(id & 255)})
	g.addresses[name] = ip
	g.names[ip] = name

	return ip, nil
}
