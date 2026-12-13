package resolver

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"testing"

	"github.com/miekg/dns"

	hostconfig "github.com/albertsko/sbxr/internal/host/config"
	"github.com/albertsko/sbxr/internal/host/network/policy"
)

const ethernet = "en0"

const config = `DNS configuration

resolver #1
  search domain[0] : office.example
  nameserver[0] : 127.0.0.1
  if_index : 14 (en0)
resolver #2
  domain : team.corp.example
  nameserver[0] : ::1
  port : 5300
  order : 101000
resolver #3
  domain : CORP.example
  nameserver[0] : 127.0.0.2
  if_index : 18 (utun4)
resolver #4
  domain : local
  options : mdns

DNS configuration (for scoped queries)
resolver #1
  domain : public.example
  nameserver[0] : 127.0.0.3
`

func TestMacRoutes(t *testing.T) {
	t.Parallel()

	const primary = "127.0.0.1:53"

	table, err := parseDNS(config)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, server string
		local        bool
	}{
		{"corp.example.", "127.0.0.2:53", true},
		{"host.team.corp.example.", "[::1]:5300", true},
		{"notcorp.example.", primary, false},
		{"public.example.", primary, false},
		{"host.office.example.", primary, true},
		{"printer.local.", "", true},
		{"printer.", primary, true},
		{"printer.home.arpa.", primary, true},
		{"printer.lan.", primary, true},
		{"printer.internal.", primary, true},
	} {
		if got, local := table.selectServer(tc.name); got != tc.server || local != tc.local {
			t.Errorf("%s: got %q host=%t", tc.name, got, local)
		}
	}

	if _, err := parseDNS("No DNS configuration available"); err == nil {
		t.Error("accepted missing DNS configuration")
	}

	if _, err := routeInterface("not in table"); err == nil {
		t.Error("accepted missing interface")
	}

	for _, iface := range []string{ethernet, "utun5", "ppp0", "ipsec0"} {
		got, err := routeInterface("destination: default\n  interface: " + iface + "\n")

		vpn := tunnel(got)
		if err != nil || vpn != (iface != ethernet) {
			t.Errorf("%s: vpn=%v error=%v", iface, vpn, err)
		}
	}
}

func question(t *testing.T, name string) (*dns.Msg, []byte) {
	t.Helper()

	query := new(dns.Msg).SetQuestion(name, dns.TypeA)

	packet, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}

	return query, packet
}

type roundTrip func(*http.Request) (*http.Response, error)

func (fn roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestDoH(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, route   string
		err           error
		status, rcode int
		want          []string
		success       bool
	}{
		{"public", auto, nil, 200, dns.RcodeSuccess, []string{security}, true},
		{"fallback", auto, syscall.ECONNREFUSED, 200, 0, []string{security, secure}, true},
		{"explicit Cloudflare", cloudflare, syscall.ECONNREFUSED, 0, 0, []string{security}, false},
		{"explicit Quad9", quad9, nil, 200, 0, []string{secure}, true},
		{"TLS", auto, x509.UnknownAuthorityError{}, 0, 0, []string{security}, false},
		{"HTTP block", auto, nil, 403, 0, []string{security}, false},
		{"redirect", auto, nil, 302, 0, []string{security}, false},
		{"negative", auto, nil, 200, dns.RcodeNameError, []string{security}, true},
		{"policy", auto, nil, 200, dns.RcodeRefused, []string{security}, true},
		{"validation", auto, nil, 200, dns.RcodeServerFailure, []string{security}, true},
		{"mismatch", auto, nil, 200, 0, []string{security}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			query, packet := question(t, "public.example.")

			reply := new(dns.Msg).SetRcode(query, tc.rcode)
			if tc.name == "mismatch" {
				reply.Id++
			}

			body, err := reply.Pack()
			if err != nil {
				t.Fatal(err)
			}

			var calls []string

			r := New(nil)
			r.discover = func(context.Context) (routes, error) { return parseDNS(config) }
			r.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				calls = append(calls, req.URL.Host)

				data, readErr := io.ReadAll(req.Body)
				if readErr != nil || !bytes.Equal(data, packet) || req.Method != http.MethodPost || req.URL.Scheme != "https" || req.URL.Path != "/dns-query" || req.Header.Get("Content-Type") != dnsMedia {
					t.Fatal("unexpected DoH request")
				}

				if req.URL.Host == security && tc.err != nil {
					return nil, tc.err
				}

				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {dnsMedia}, "Location": {"https://elsewhere.example"}}, Body: io.NopCloser(bytes.NewReader(body))}, nil
			})

			got, err := r.Resolve(t.Context(), tc.route, packet)
			if !slices.Equal(calls, tc.want) || (err == nil) != tc.success || (tc.success && !bytes.Equal(got, body)) {
				t.Fatalf("providers=%v error=%v response=%x", calls, err, got)
			}
		})
	}
}

func TestHostRoutes(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig

	conn, err := lc.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	port := conn.LocalAddr().(*net.UDPAddr).Port

	listener, err := lc.Listen(t.Context(), "tcp4", conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	handler := dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		reply := new(dns.Msg).SetReply(q)
		reply.Truncated = w.LocalAddr().Network() == "udp"
		reply.Answer = []dns.RR{&dns.A{
			Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 37},
			A:   net.IPv4(192, 0, 2, 1),
		}}
		w.WriteMsg(reply)
	})
	for _, server := range []*dns.Server{{PacketConn: conn, Handler: handler}, {Listener: listener, Handler: handler}} {
		ready := make(chan struct{})

		server.NotifyStartedFunc = func() { close(ready) }
		go server.ActivateAndServe()

		<-ready

		t.Cleanup(func() { _ = server.Shutdown() })
	}

	changes := 0
	r := New(func() { changes++ })
	r.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("unexpected DoH") })

	var failed bool

	iface := ethernet

	r.discover = func(context.Context) (routes, error) {
		table, parseErr := parseDNS(fmt.Sprintf("resolver #1\nnameserver[0] : 127.0.0.1\nport : %d\n", port))

		table.iface = iface
		if failed {
			return table, errors.New("route unavailable")
		}

		return table, parseErr
	}
	query, packet := question(t, "public.example.")
	check := func(route string, want int) {
		t.Helper()
		data, resolveErr := r.Resolve(t.Context(), route, packet)

		var reply dns.Msg
		if resolveErr != nil || reply.Unpack(data) != nil || reply.Truncated || reply.Id != query.Id || changes != want {
			t.Fatalf("route=%s error=%v changes=%d reply=%v", route, resolveErr, changes, reply)
		}

		if len(reply.Answer) != 1 || reply.Answer[0].Header().Ttl != 37 {
			t.Fatalf("host TTL lost: %v", reply.Answer)
		}
	}
	check(host, 0)

	iface = "utun3"

	check(auto, 1)
	check(auto, 1)

	iface = "utun8"

	check(auto, 2)

	iface, failed = ethernet, true

	check(auto, 3)

	failed = false

	if err := r.Refresh(t.Context()); err != nil || changes != 4 {
		t.Fatalf("refresh: %v changes=%d", err, changes)
	}
}

func TestFirstGrantAfterDiscoveryChange(t *testing.T) {
	t.Parallel()

	var p *policy.Policy

	r := New(func() { p.Invalidate() })

	var settings hostconfig.Settings

	settings.Egress, settings.DNS = "hostnames", auto
	p = policy.New(settings, r)
	query, packet := question(t, "public.example.")
	reply := new(dns.Msg).SetReply(query)

	rr, err := dns.NewRR("public.example. 37 IN A 192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}

	reply.Answer = []dns.RR{rr}

	body, err := reply.Pack()
	if err != nil {
		t.Fatal(err)
	}

	r.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {dnsMedia}}, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	for _, iface := range []string{"en0", "en1"} {
		r.discover = func(context.Context) (routes, error) {
			table, parseErr := parseDNS(config)
			table.iface = iface

			return table, parseErr
		}

		if _, err := p.DNS(t.Context(), packet); err != nil {
			t.Fatal(err)
		}

		if !p.Allow(netip.MustParseAddr("192.0.2.1")) {
			t.Fatalf("no grant on %s", iface)
		}
	}
}
