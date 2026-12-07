package network

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/albertsko/sbxr/internal/vm"
)

const (
	routeEUName     = "a.eu.corp.example."
	routePublicName = "example.com."
	routeCloudflare = "cloudflare"
	hostServfail    = "SERVFAIL"
	hostTimeout     = "timeout"
	hostTruncated   = "UDP truncation"
	hostInvalid     = "invalid"
	hostTCPTimeout  = "tcp timeout"
)

func TestRouteSingleResolver(t *testing.T) {
	t.Parallel()

	host := dnsScope{Servers: []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:53")}}
	corp := dnsScope{Domains: []string{"corp.example"}, IfIndex: 4, Order: 20}
	eu := dnsScope{Domains: []string{"eu.corp.example."}, IfIndex: 5, Order: 30}
	preferred := dnsScope{Domains: []string{"CORP.EXAMPLE."}, IfIndex: 6, Order: 10}
	root := dnsScope{Domains: []string{"."}, IfIndex: 7}
	emptyRoot := dnsScope{Domains: []string{""}, IfIndex: 8}
	state := dnsSnapshot{Default: host, Split: []dnsScope{corp, eu, preferred}, Search: []string{"office.example"}}

	public := dnsRoute{Public: true}
	for _, tt := range []struct {
		name  string
		cfg   vm.DNS
		state dnsSnapshot
		want  dnsRoute
	}{
		{routeEUName, vm.DNS{}, state, dnsRoute{Host: eu}},
		{"notcorp.example.", vm.DNS{}, state, public},
		{"printer", vm.DNS{}, state, dnsRoute{Host: host}},
		{"printer.", vm.DNS{}, state, dnsRoute{Host: host}},
		{"x.HOME.ARPA.", vm.DNS{}, state, dnsRoute{Host: host}},
		{"home.arpa.", vm.DNS{}, state, dnsRoute{Host: host}},
		{"x.local.", vm.DNS{}, state, dnsRoute{Host: host}},
		{"x.internal.", vm.DNS{}, state, dnsRoute{Host: host}},
		{"x.lan.", vm.DNS{}, state, dnsRoute{Host: host}},
		{"corp.example.", vm.DNS{}, state, dnsRoute{Host: preferred}},
		{"X.CORP.EXAMPLE.", vm.DNS{}, state, dnsRoute{Host: preferred}},
		{"a.office.example.", vm.DNS{}, state, dnsRoute{Host: host}},
		{routePublicName, vm.DNS{}, dnsSnapshot{Default: host}, public},
		{routePublicName, vm.DNS{}, dnsSnapshot{Default: host, VPNDefault: true}, dnsRoute{Host: host}},
		{routePublicName, vm.DNS{}, dnsSnapshot{Default: host, ReadErr: errors.New("discovery")}, dnsRoute{Host: host}},
		{
			routePublicName,
			vm.DNS{Mode: routeCloudflare},
			dnsSnapshot{Default: host, ReadErr: errors.New("discovery")},
			dnsRoute{Host: host},
		},
		{routePublicName, vm.DNS{Mode: "host"}, state, dnsRoute{Host: host}},
		{routeEUName, vm.DNS{Mode: "host"}, state, dnsRoute{Host: eu}},
		{routeEUName, vm.DNS{Mode: routeCloudflare}, state, public},
		{"a.office.example.", vm.DNS{Mode: routeCloudflare}, state, public},
		{"printer", vm.DNS{Mode: routeCloudflare}, state, public},
		{
			routeEUName,
			vm.DNS{Mode: routeCloudflare, PrivateDomains: []string{"corp.example"}},
			state,
			dnsRoute{Host: eu},
		},
		{"private.example.", vm.DNS{PrivateDomains: []string{"PRIVATE.EXAMPLE."}}, state, dnsRoute{Host: host}},
		{"notprivate.example.", vm.DNS{PrivateDomains: []string{"private.example"}}, state, public},
		{routePublicName, vm.DNS{}, dnsSnapshot{Split: []dnsScope{root}}, dnsRoute{Host: root}},
		{routePublicName, vm.DNS{}, dnsSnapshot{Split: []dnsScope{emptyRoot}}, dnsRoute{Host: emptyRoot}},
		{routeEUName, vm.DNS{}, dnsSnapshot{Split: []dnsScope{root, eu}}, dnsRoute{Host: eu}},
	} {
		t.Run(tt.name+"/"+tt.cfg.Mode, func(t *testing.T) {
			t.Parallel()

			if got := chooseRoute(tt.cfg, tt.state, tt.name); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("route = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func hostDNSFixture(t *testing.T, handler dns.HandlerFunc) netip.AddrPort {
	t.Helper()

	var lc net.ListenConfig

	tcp, err := lc.Listen(t.Context(), tcpNetwork, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	udp, err := lc.ListenPacket(t.Context(), "udp", tcp.Addr().String())
	if err != nil {
		_ = tcp.Close()

		t.Fatal(err)
	}

	for _, server := range []*dns.Server{
		{Listener: tcp, Handler: handler}, {PacketConn: udp, Handler: handler},
	} {
		ready := make(chan struct{})
		done := make(chan struct{})
		server.NotifyStartedFunc = func() { close(ready) }

		go func() {
			defer close(done)

			if err := server.ActivateAndServe(); err != nil {
				t.Error(err)
			}
		}()

		<-ready
		t.Cleanup(func() {
			if err := server.Shutdown(); err != nil {
				t.Error(err)
			}

			<-done
		})
	}

	return netip.MustParseAddrPort(tcp.Addr().String())
}

func TestHostExchangeSingleEndpoint(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{
		"success", hostServfail, dohNegativeReply, hostTimeout, hostTruncated, hostInvalid, hostTCPTimeout,
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			var udp, tcp, other atomic.Int32

			first := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
				isTCP := w.LocalAddr().Network() == tcpNetwork
				if isTCP {
					tcp.Add(1)
				} else {
					udp.Add(1)
				}

				if mode == hostTimeout || (mode == hostTCPTimeout && isTCP) {
					return
				}

				reply := new(dns.Msg).SetReply(q)

				switch mode {
				case hostServfail:
					reply.Rcode = dns.RcodeServerFailure
				case dohNegativeReply:
					reply.Rcode = dns.RcodeNameError
				case hostTruncated, hostTCPTimeout:
					reply.Truncated = !isTCP
				case hostInvalid:
					reply.Question[0].Name = "wrong.example."
				}

				if err := w.WriteMsg(reply); err != nil {
					t.Error(err)
				}
			})
			second := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
				other.Add(1)

				_ = w.WriteMsg(new(dns.Msg).SetReply(q))
			})

			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()

			start := time.Now()
			result, err := exchangeHost(ctx, dnsScope{Servers: []netip.AddrPort{first, second}},
				new(dns.Msg).SetQuestion("example.test.", dns.TypeA))

			wantError := mode == hostTimeout || mode == hostInvalid || mode == hostTCPTimeout
			if (err != nil) != wantError {
				t.Fatalf("error = %v, want error %v", err, wantError)
			}

			wantTCP := int32(0)
			if mode == hostTruncated || mode == hostTCPTimeout {
				wantTCP = 1
			}

			if udp.Load() != 1 || tcp.Load() != wantTCP || other.Load() != 0 {
				t.Fatalf(
					"requests UDP/TCP/other = %d/%d/%d, want 1/%d/0",
					udp.Load(),
					tcp.Load(),
					other.Load(),
					wantTCP,
				)
			}

			if time.Since(start) > time.Second {
				t.Fatal("exchange exceeded shared deadline")
			}

			if wantError {
				return
			}

			wantCode := dns.RcodeSuccess
			if mode == hostServfail {
				wantCode = dns.RcodeServerFailure
			}

			if mode == dohNegativeReply {
				wantCode = dns.RcodeNameError
			}

			if result.Rcode != wantCode || result.Truncated {
				t.Fatalf("reply = %v", result)
			}
		})
	}
}

func TestHostExchangeUnavailable(t *testing.T) {
	t.Parallel()

	for _, servers := range [][]netip.AddrPort{nil, {{}}, {netip.MustParseAddrPort("127.0.0.1:0")}} {
		if _, err := exchangeHost(t.Context(), dnsScope{Servers: servers},
			new(dns.Msg).SetQuestion("example.test.", dns.TypeA)); err == nil {
			t.Fatalf("servers %v returned no error", servers)
		}
	}

	var lc net.ListenConfig

	closed, err := lc.Listen(t.Context(), tcpNetwork, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	endpoint := netip.MustParseAddrPort(closed.Addr().String())
	_ = closed.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	if _, err := exchangeHost(ctx, dnsScope{Servers: []netip.AddrPort{endpoint}},
		new(dns.Msg).SetQuestion("example.test.", dns.TypeA)); err == nil {
		t.Fatal("unreachable endpoint returned no error")
	}
}

func TestHostExchangeBoundedAndValidatedTCP(t *testing.T) {
	t.Parallel()
	t.Run("bounded without caller deadline", func(t *testing.T) {
		t.Parallel()
		endpoint := hostDNSFixture(t, func(dns.ResponseWriter, *dns.Msg) {})
		started := time.Now()

		_, err := exchangeHost(t.Context(), dnsScope{Servers: []netip.AddrPort{endpoint}},
			new(dns.Msg).SetQuestion("example.test.", dns.TypeA))
		if err == nil || time.Since(started) > 6*time.Second {
			t.Fatalf("exchange after %s: %v", time.Since(started), err)
		}
	})
	t.Run("TCP question mismatch", func(t *testing.T) {
		t.Parallel()

		var requests atomic.Int32

		endpoint := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
			requests.Add(1)

			reply := new(dns.Msg).SetReply(q)

			reply.Truncated = w.LocalAddr().Network() == udpNetwork
			if !reply.Truncated {
				reply.Question[0].Name = "wrong.example."
			}

			_ = w.WriteMsg(reply)
		})

		_, err := exchangeHost(t.Context(), dnsScope{Servers: []netip.AddrPort{endpoint}},
			new(dns.Msg).SetQuestion("example.test.", dns.TypeA))
		if err == nil || requests.Load() != 2 {
			t.Fatalf("exchange error %v after %d requests", err, requests.Load())
		}
	})
}
