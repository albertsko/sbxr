package network

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
)

const (
	dnsTestAuto     = "auto"
	dnsTestHost     = "host"
	dnsTestDomain   = "corp.example"
	dnsFailedWrite  = "failed write"
	dnsCanceled     = "canceled"
	dnsDuplicate    = "duplicate event"
	dnsTruncated    = "truncated"
	dnsNegative     = "negative"
	dnsUnrelated    = "unrelated"
	dnsStartupWatch = "startup watch"
	dnsWatchLoss    = "watch loss"
	dnsECH          = "ECH"
	dnsBadOpcode    = "opcode"
	dnsBadClass     = "class"
	dnsShortQuery   = "short"
)

func TestRouteChangeDuringAnswer(t *testing.T) {
	t.Parallel()

	for _, identity := range []bool{false, true} {
		t.Run(
			fmt.Sprint("source identity ", identity),
			func(t *testing.T) { t.Parallel(); testRouteChangeDuringAnswer(t, identity) },
		)
	}
}

func testRouteChangeDuringAnswer(t *testing.T, identity bool) {
	t.Helper()

	arrived, release := make(chan struct{}), make(chan struct{})
	old := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
		close(arrived)
		<-release

		answer := new(dns.Msg).SetReply(q)
		answer.Answer = []dns.RR{
			&dns.A{
				Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300},
				A:   net.ParseIP("192.0.2.7"),
			},
		}
		_ = w.WriteMsg(answer)
	})

	var publicQueries atomic.Int32

	public, _ := dohFixture(t, func(http.ResponseWriter, *http.Request) { publicQueries.Add(1) })
	g := newGate("hostnames")
	service := &dnsService{gate: g, config: vm.DNS{Mode: dnsTestAuto}, public: public}
	state := dnsSnapshot{Split: []dnsScope{{Domains: []string{dnsTestDomain}, Servers: []netip.AddrPort{old}}}}
	service.publish(state)

	q := new(dns.Msg).SetQuestion("db.corp.example.", dns.TypeA)
	q.Id = 1234

	wire, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}

	result := make(chan *dns.Msg, 1)

	done := make(chan error, 1)

	go func() {
		query := DNSQuery{Transport: udpNetwork, Message: wire}
		done <- service.Resolve(t.Context(), query, func(data []byte) error {
			response := new(dns.Msg)

			err := response.Unpack(data)
			result <- response

			if err != nil {
				return fmt.Errorf("unpack DNS reply: %w", err)
			}

			return nil
		})
	}()

	<-arrived

	if identity {
		state.SourceIdentity = "replacement VPN upstream"
	} else {
		state = dnsSnapshot{}
	}

	service.publish(state)
	close(release)

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	answer := <-result
	if answer.Rcode != dns.RcodeServerFailure || answer.Id != 1234 || len(answer.Question) != 1 ||
		answer.Question[0] != q.Question[0] {
		t.Errorf("old-route reply = %v; want SERVFAIL with original ID and question", answer)
	}

	if g.allows(netip.MustParseAddr("192.0.2.7"), time.Now()) {
		t.Error("old-route answer restored a grant after flush")
	}

	if publicQueries.Load() != 0 {
		t.Errorf("public private-name queries = %d, want 0", publicQueries.Load())
	}
}

func TestDNSDelivery(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{
		"delivered", dnsFailedWrite, dnsCanceled, dnsDuplicate, dnsTruncated, dnsNegative, dnsUnrelated,
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			g := newGate("hostnames", "db.corp.example")
			service := &dnsService{gate: g, config: vm.DNS{Mode: dnsTestHost}}
			endpoint := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
				if mode == dnsCanceled {
					cancel()
				}

				answer := new(dns.Msg).SetReply(q)

				answer.Answer = []dns.RR{
					&dns.A{
						Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
						A:   net.ParseIP("192.0.2.7"),
					},
				}
				if mode == dnsNegative {
					answer.Rcode = dns.RcodeNameError
				}

				if mode == dnsUnrelated {
					answer.Answer[0].Header().Name = "unrelated.example."
				}

				if mode == dnsTruncated {
					for range 40 {
						answer.Answer = append(answer.Answer, answer.Answer[0])
					}

					if w.LocalAddr().Network() == udpNetwork {
						answer.Answer = nil
						answer.Truncated = true
					}
				}

				if mode == dnsDuplicate {
					service.publish(dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpointFromWriter(w)}}})
				}

				_ = w.WriteMsg(answer)
			})
			service.publish(dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpoint}}})

			q := new(dns.Msg).SetQuestion("db.corp.example.", dns.TypeA)

			wire, err := q.Pack()
			if err != nil {
				t.Fatal(err)
			}

			var answer *dns.Msg

			deliveredSize := 0

			err = service.Resolve(ctx, DNSQuery{Transport: udpNetwork, Message: wire}, func(data []byte) error {
				if mode == dnsFailedWrite {
					return io.ErrShortWrite
				}

				deliveredSize = len(data)
				answer = new(dns.Msg)

				return answer.Unpack(data)
			})
			if mode == dnsFailedWrite || mode == dnsCanceled {
				if err == nil {
					t.Error("undelivered answer succeeded")
				}
			} else if err != nil {
				t.Fatal(err)
			}

			want := mode == "delivered" || mode == dnsDuplicate
			wantNameGrant(t, g, "db.corp.example", netip.MustParseAddr("192.0.2.7"), time.Now(), want)

			if allowed := g.allows(netip.MustParseAddr("192.0.2.7"), time.Now()); allowed != want {
				t.Errorf("grant = %v, want %v", allowed, want)
			}

			if mode == dnsCanceled && answer != nil {
				t.Error("canceled answer was delivered")
			}

			if mode == dnsTruncated && (answer == nil || !answer.Truncated || deliveredSize > 512) {
				t.Errorf("UDP answer was not fitted: %v", answer)
			}

			if mode == dnsNegative && (answer == nil || answer.Rcode != dns.RcodeNameError) {
				t.Errorf("negative answer lost: %v", answer)
			}
		})
	}
}

func endpointFromWriter(w dns.ResponseWriter) netip.AddrPort {
	return netip.MustParseAddrPort(w.LocalAddr().String())
}

func TestDNSRejectsInvalidQuery(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"response", dnsBadOpcode, dnsBadClass, "multiple", "trailing", dnsShortQuery} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			var requests atomic.Int32

			endpoint := hostDNSFixture(
				t,
				func(w dns.ResponseWriter, q *dns.Msg) { requests.Add(1); _ = w.WriteMsg(new(dns.Msg).SetReply(q)) },
			)
			service := &dnsService{
				gate:   newGate("hostnames"),
				config: vm.DNS{Mode: dnsTestHost},
				state:  dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpoint}}},
			}
			q := new(dns.Msg).SetQuestion("example.test.", dns.TypeA)

			switch mode {
			case "response":
				q.Response = true
			case dnsBadOpcode:
				q.Opcode = dns.OpcodeUpdate
			case dnsBadClass:
				q.Question[0].Qclass = dns.ClassCHAOS
			case "multiple":
				q.Question = append(q.Question, q.Question[0])
			}

			wire, err := q.Pack()
			if err != nil {
				t.Fatal(err)
			}

			if mode == "trailing" {
				wire = append(wire, 0)
			}

			if mode == dnsShortQuery {
				wire = []byte{0}
			}

			delivered := false

			err = service.Resolve(
				t.Context(),
				DNSQuery{Transport: udpNetwork, Message: wire},
				func([]byte) error { delivered = true; return nil },
			)
			if err == nil || delivered || requests.Load() != 0 {
				t.Errorf("invalid query: error=%v delivered=%v upstream=%d", err, delivered, requests.Load())
			}
		})
	}
}

func TestDNSDiscoveryRecovery(t *testing.T) {
	t.Parallel()

	for _, failure := range []string{"startup read", dnsStartupWatch, "refresh read", dnsWatchLoss} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()

			var (
				broken   atomic.Bool
				watching atomic.Int32
			)

			broken.Store(failure == "startup read" || failure == dnsStartupWatch)

			events := make(chan struct{}, 1)
			lost := make(chan struct{}, 1)

			var privateRequests, fallbackRequests atomic.Int32

			private := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
				privateRequests.Add(1)

				answer := new(dns.Msg).SetReply(q)
				answer.Answer = []dns.RR{
					&dns.A{
						Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
						A:   net.ParseIP("192.0.2.7"),
					},
				}
				_ = w.WriteMsg(answer)
			})
			fallback := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
				fallbackRequests.Add(1)

				_ = w.WriteMsg(new(dns.Msg).SetRcode(q, dns.RcodeNameError))
			})
			source := dnsSource{
				read: func(context.Context) (dnsSnapshot, error) {
					if broken.Load() && failure != dnsStartupWatch && failure != dnsWatchLoss {
						return dnsSnapshot{}, errors.New("read failed")
					}

					return dnsSnapshot{
						Split: []dnsScope{{Domains: []string{dnsTestDomain}, Servers: []netip.AddrPort{private}}},
					}, nil
				},
				fallback: func(context.Context) (dnsScope, error) {
					return dnsScope{Servers: []netip.AddrPort{fallback}}, nil
				},
				watch: func(ctx context.Context, changed func()) error {
					watching.Add(1)

					if broken.Load() && (failure == dnsStartupWatch || failure == dnsWatchLoss) {
						return errors.New("watch failed")
					}

					changed()

					for {
						select {
						case <-ctx.Done():
							return nil
						case <-events:
							changed()
						case <-lost:
							return errors.New("watch disconnected")
						}
					}
				},
				retry: 20 * time.Millisecond,
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			service := &dnsService{gate: newGate("hostnames"), config: vm.DNS{Mode: dnsTestAuto}}

			service.start(ctx, source)
			defer service.close()

			query := new(dns.Msg).SetQuestion("db.corp.example.", dns.TypeA)

			wire, err := query.Pack()
			if err != nil {
				t.Fatal(err)
			}

			resolve := func() int {
				result := new(dns.Msg)

				if err := service.Resolve(
					ctx,
					DNSQuery{Transport: udpNetwork, Message: wire},
					func(data []byte) error { return result.Unpack(data) },
				); err != nil {
					t.Fatal(err)
				}

				return result.Rcode
			}

			waitCode := func(want int) {
				t.Helper()

				deadline := time.Now().Add(time.Second)
				for time.Now().Before(deadline) {
					if resolve() == want {
						return
					}

					time.Sleep(5 * time.Millisecond)
				}

				t.Fatalf("DNS did not recover to rcode %d", want)
			}
			if failure == "refresh read" || failure == dnsWatchLoss {
				waitCode(dns.RcodeSuccess)
				broken.Store(true)

				if failure == dnsWatchLoss {
					lost <- struct{}{}
				} else {
					events <- struct{}{}
				}
			}

			waitCode(dns.RcodeNameError)

			if service.gate.allows(netip.MustParseAddr("192.0.2.7"), time.Now()) {
				t.Error("discovery loss retained a grant")
			}

			before := privateRequests.Load()

			for range 3 {
				if got := resolve(); got != dns.RcodeNameError {
					t.Fatalf("unknown route rcode = %d", got)
				}
			}

			if privateRequests.Load() != before {
				t.Error("unknown state reused a scoped resolver")
			}

			broken.Store(false)
			waitCode(dns.RcodeSuccess)

			if !service.gate.allows(netip.MustParseAddr("192.0.2.7"), time.Now()) {
				t.Error("recovery answer did not authorize immediate dial")
			}

			if fallbackRequests.Load() == 0 || watching.Load() == 0 {
				t.Fatal("fallback or subscription unused")
			}
		})
	}
}

func TestDNSRejectsTrailingHostAnswer(t *testing.T) {
	t.Parallel()
	endpoint := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
		answer := new(dns.Msg).SetReply(q)
		answer.Answer = []dns.RR{
			&dns.A{
				Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.ParseIP("192.0.2.7"),
			},
		}

		wire, err := answer.Pack()
		if err != nil {
			t.Error(err)
			return
		}

		_, _ = w.Write(append(wire, 0))
	})
	service := &dnsService{
		gate:   newGate("hostnames"),
		config: vm.DNS{Mode: dnsTestHost},
		state:  dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpoint}}},
	}
	q := new(dns.Msg).SetQuestion("db.corp.example.", dns.TypeA)

	wire, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}

	answer := new(dns.Msg)

	if err := service.Resolve(
		t.Context(),
		DNSQuery{Transport: udpNetwork, Message: wire},
		func(data []byte) error { return answer.Unpack(data) },
	); err != nil {
		t.Fatal(err)
	}

	if answer.Rcode != dns.RcodeServerFailure || service.gate.allows(netip.MustParseAddr("192.0.2.7"), time.Now()) {
		t.Fatalf("malformed answer authorized dial: %v", answer)
	}
}

func TestDNSCloseCancelsExchange(t *testing.T) {
	t.Parallel()

	arrived := make(chan struct{})
	endpoint := hostDNSFixture(t, func(dns.ResponseWriter, *dns.Msg) { close(arrived) })
	service := &dnsService{gate: newGate("hostnames"), config: vm.DNS{Mode: dnsTestHost}}
	source := dnsSource{
		read: func(context.Context) (dnsSnapshot, error) {
			return dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpoint}}}, nil
		},
		fallback: func(context.Context) (dnsScope, error) { return dnsScope{}, nil },
		watch:    func(ctx context.Context, changed func()) error { changed(); <-ctx.Done(); return nil },
		retry:    time.Second,
	}
	service.start(t.Context(), source)

	q := new(dns.Msg).SetQuestion("db.corp.example.", dns.TypeA)

	wire, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)

	go func() {
		query := DNSQuery{Transport: udpNetwork, Message: wire}
		done <- service.Resolve(t.Context(), query, func([]byte) error { return nil })
	}()

	<-arrived

	started := time.Now()

	service.close()

	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("close took %s, want cancellation within one second", elapsed)
	}

	if err := <-done; err == nil {
		t.Fatal("closed DNS query succeeded")
	}
}

func TestDNSRoutingAndPackets(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{
		"auto empty", dnsTestHost, "private", routeCloudflare, "unknown", "unknown empty",
		"full VPN", "search domain", dnsECH,
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			var hostCount, publicCount atomic.Int32

			reply := func(q *dns.Msg) *dns.Msg {
				answer := new(dns.Msg).SetReply(q)

				record, _ := dns.NewRR(q.Question[0].Name + " 60 IN A 192.0.2.7")
				if mode == dnsECH {
					record, _ = dns.NewRR(q.Question[0].Name + " 60 IN HTTPS 1 . ech=AQID")
				}

				answer.Answer = []dns.RR{record}

				return answer
			}
			endpoint := hostDNSFixture(
				t,
				func(w dns.ResponseWriter, q *dns.Msg) { hostCount.Add(1); _ = w.WriteMsg(reply(q)) },
			)
			public, _ := dohFixture(t, func(w http.ResponseWriter, r *http.Request) {
				publicCount.Add(1)

				wire, _ := io.ReadAll(r.Body)

				q := new(dns.Msg)
				if err := q.Unpack(wire); err != nil {
					t.Error(err)
					return
				}

				data, err := reply(q).Pack()
				if err != nil {
					t.Error(err)
					return
				}

				w.Header().Set("Content-Type", "application/dns-message")
				_, _ = w.Write(data)
			})
			state := dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpoint}}}
			config := vm.DNS{Mode: dnsTestAuto}
			wantPublic, wantHost, wantCode := int32(0), int32(1), dns.RcodeSuccess

			switch mode {
			case "auto empty":
				state = dnsSnapshot{}
				wantPublic, wantHost = 1, 0
			case dnsECH:
				wantPublic, wantHost = 1, 0
			case dnsTestHost:
				config.Mode = dnsTestHost
			case "private":
				config.PrivateDomains = []string{"example.com"}
			case routeCloudflare:
				config.Mode = routeCloudflare
				state.VPNDefault = true
				wantPublic, wantHost = 1, 0
			case "unknown":
				state.ReadErr = errDNSDiscovery
			case "unknown empty":
				state = dnsSnapshot{ReadErr: errDNSDiscovery}
				wantHost, wantCode = 0, dns.RcodeServerFailure
			case "full VPN":
				state.VPNDefault = true
			case "search domain":
				state.Search = []string{"example.com"}
			}

			service := &dnsService{gate: newGate("hostnames"), config: config, state: state, public: public}

			q := new(dns.Msg).SetQuestion("www.example.com.", dns.TypeA)
			if mode == dnsECH {
				q.Question[0].Qtype = dns.TypeHTTPS
			}

			wire, err := q.Pack()
			if err != nil {
				t.Fatal(err)
			}

			answer := new(dns.Msg)

			if err := service.Resolve(
				t.Context(),
				DNSQuery{Transport: tcpNetwork, Message: wire},
				func(data []byte) error { return answer.Unpack(data) },
			); err != nil {
				t.Fatal(err)
			}

			if answer.Rcode != wantCode || hostCount.Load() != wantHost || publicCount.Load() != wantPublic {
				t.Fatalf(
					"rcode=%d host=%d public=%d; want %d/%d/%d",
					answer.Rcode,
					hostCount.Load(),
					publicCount.Load(),
					wantCode,
					wantHost,
					wantPublic,
				)
			}

			if mode == dnsECH &&
				(len(answer.Answer) != 1 || !strings.Contains(answer.Answer[0].String(), `ech="AQID"`)) {
				t.Fatalf("HTTPS ECH was changed: %v", answer)
			}
		})
	}
}

func TestDNSHandoffSerializesDial(t *testing.T) {
	t.Parallel()
	endpoint := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
		reply := new(dns.Msg).SetReply(q)
		record, _ := dns.NewRR(q.Question[0].Name + " 60 IN A 192.0.2.7")
		reply.Answer = []dns.RR{record}
		_ = w.WriteMsg(reply)
	})
	service := &dnsService{
		gate:   newGate("hostnames"),
		config: vm.DNS{Mode: dnsTestHost},
		state:  dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpoint}}},
	}
	query := new(dns.Msg).SetQuestion("example.com.", dns.TypeA)

	wire, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}

	dial := make(chan bool, 1)

	if err := service.Resolve(t.Context(), DNSQuery{Transport: tcpNetwork, Message: wire}, func([]byte) error {
		started := make(chan struct{})
		go func() { close(started); dial <- service.gate.allows(netip.MustParseAddr("192.0.2.7"), time.Now()) }()

		<-started

		select {
		case <-dial:
			return errors.New("dial observed incomplete DNS handoff")
		case <-time.After(20 * time.Millisecond):
		}

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if !<-dial {
		t.Error("immediate dial did not see delivered grant")
	}
}

func TestDNSDiagnosticIsBounded(t *testing.T) {
	t.Parallel()

	var (
		reads    atomic.Int32
		messages []string
	)

	service := &dnsService{
		gate:       newGate("hostnames"),
		diagnostic: func(message string) { messages = append(messages, message) },
	}
	source := dnsSource{
		read: func(context.Context) (dnsSnapshot, error) {
			if reads.Add(1)%2 == 1 {
				return dnsSnapshot{}, errors.New("discovery failed")
			}

			return dnsSnapshot{}, nil
		},
		fallback: func(context.Context) (dnsScope, error) { return dnsScope{}, nil },
		watch: func(ctx context.Context, changed func()) error {
			changed()

			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()

			for {
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
					changed()
				}
			}
		},
		retry: time.Millisecond,
	}
	service.start(t.Context(), source)

	deadline := time.Now().Add(time.Second)
	for reads.Load() < 10 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	service.close()

	if len(messages) != 1 || !strings.Contains(messages[0], "unavailable") {
		t.Fatalf("diagnostics = %v, want one unavailable transition", messages)
	}
}

func TestDNSSourceIdentity(t *testing.T) {
	t.Parallel()

	const (
		domain = "domain:7:corp.example"
		server = "dns:8:192.0.2.54:53"
	)

	first := dnsSourceIdentity([]string{"dns:7:192.0.2.53:53", domain, server})
	reordered := dnsSourceIdentity(
		[]string{server, domain, "dns:7:192.0.2.53:53", domain},
	)
	changed := dnsSourceIdentity([]string{"dns:7:192.0.2.55:53", domain, server})

	if first != reordered {
		t.Error("equivalent resolver source data has different identity")
	}

	if first == changed {
		t.Error("changed upstream has the same identity")
	}
}

func TestDNSDiagnosticRecovery(t *testing.T) {
	t.Parallel()

	var (
		reads    atomic.Int32
		messages []string
	)

	service := &dnsService{
		gate:       newGate("hostnames"),
		diagnostic: func(message string) { messages = append(messages, message) },
	}
	source := dnsSource{
		read: func(context.Context) (dnsSnapshot, error) {
			if reads.Add(1) == 1 {
				return dnsSnapshot{}, errors.New("discovery failed")
			}

			return dnsSnapshot{}, nil
		},
		fallback: func(context.Context) (dnsScope, error) { return dnsScope{}, nil },
		watch:    func(ctx context.Context, changed func()) error { changed(); <-ctx.Done(); return nil },
		retry:    10 * time.Millisecond,
	}
	service.start(t.Context(), source)
	time.Sleep(1100 * time.Millisecond)
	service.close()

	if len(messages) != 2 || !strings.Contains(messages[1], "refreshed") {
		t.Fatalf("recovery diagnostic was lost: %v", messages)
	}
}

func TestDNSLossInvalidatesBeforeFallback(t *testing.T) {
	t.Parallel()
	endpoint := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
		reply := new(dns.Msg).SetReply(q)
		record, _ := dns.NewRR(q.Question[0].Name + " 60 IN A 192.0.2.7")
		reply.Answer = []dns.RR{record}
		_ = w.WriteMsg(reply)
	})

	var broken atomic.Bool

	event, falling, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	service := &dnsService{gate: newGate("hostnames"), config: vm.DNS{Mode: dnsTestHost}}
	source := dnsSource{
		read: func(context.Context) (dnsSnapshot, error) {
			if broken.Load() {
				return dnsSnapshot{}, errors.New("discovery failed")
			}

			return dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpoint}}}, nil
		},
		fallback: func(ctx context.Context) (dnsScope, error) {
			if err := ctx.Err(); err != nil {
				return dnsScope{}, fmt.Errorf("read fallback: %w", err)
			}

			close(falling)

			select {
			case <-release:
			case <-ctx.Done():
			}

			return dnsScope{}, nil
		},
		watch: func(ctx context.Context, changed func()) error {
			changed()

			select {
			case <-event:
				changed()
			case <-ctx.Done():
				return nil
			}

			<-ctx.Done()

			return nil
		},
		retry: time.Hour,
	}

	service.start(t.Context(), source)
	defer service.close()

	q := new(dns.Msg).SetQuestion("db.corp.example.", dns.TypeA)

	wire, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}

	answer := new(dns.Msg)
	resolve := func() {
		t.Helper()

		if err := service.Resolve(
			t.Context(),
			DNSQuery{Transport: udpNetwork, Message: wire},
			func(data []byte) error { return answer.Unpack(data) },
		); err != nil {
			t.Fatal(err)
		}
	}
	resolve()

	if !service.gate.allows(netip.MustParseAddr("192.0.2.7"), time.Now()) {
		t.Fatal("initial grant missing")
	}

	broken.Store(true)
	close(event)
	<-falling

	if service.gate.allows(netip.MustParseAddr("192.0.2.7"), time.Now()) {
		t.Error("grant survived discovery loss while fallback was blocked")
	}

	resolve()

	if answer.Rcode != dns.RcodeServerFailure {
		t.Errorf("stale route remained usable during fallback read: %v", answer)
	}

	close(release)
}
