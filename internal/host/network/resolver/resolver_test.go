package resolver

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/miekg/dns"
)

const (
	testReasonAllow   = "allow_rule"
	testReasonDeny    = "deny_rule"
	testReasonDefault = "default_deny"
	testTransportUDP  = "udp"
	blockedTestName   = "blocked.test"
	cnameTestName     = "cname.test"
	dnameTestName     = "host.old.test"
	svcbTestName      = "alias-svc.test"
	testHostName      = "dev"
)

func TestResolverRefusesKnownDenyBeforeUpstream(t *testing.T) {
	t.Parallel()

	var (
		upstreamCalls atomic.Int32
		refusedCalls  atomic.Int32
	)

	resolver := newTestResolver(t, Options{
		Host: testHostName,
		DecideName: func(string) (bool, string, string) {
			return false, testReasonDeny, blockedTestName
		},
		DecideAddr: allowEveryAddress,
		Upstreams: func(context.Context, string) ([]netip.AddrPort, error) {
			upstreamCalls.Add(1)
			return nil, errors.New("must not be called")
		},
		OnRefused: func(name string, qtype uint16, reason, rule string) {
			refusedCalls.Add(1)

			if name != blockedTestName ||
				qtype != dns.TypeA ||
				reason != testReasonDeny ||
				rule != blockedTestName {
				t.Errorf(
					"refusal = (%q, %d, %q, %q), want blocked A deny",
					name,
					qtype,
					reason,
					rule,
				)
			}
		},
	})

	response := resolveQuery(t, resolver, blockedTestName, dns.TypeA)
	if response.Rcode != dns.RcodeRefused {
		t.Fatalf("rcode = %s, want REFUSED", dns.RcodeToString[response.Rcode])
	}

	if got := upstreamCalls.Load(); got != 0 {
		t.Errorf("upstream calls = %d, want 0", got)
	}

	if got := refusedCalls.Load(); got != 1 {
		t.Errorf("refused calls = %d, want 1", got)
	}
}

func TestResolverGenerationAwareRefusalRequiresAvailableState(t *testing.T) {
	t.Parallel()

	tracker := NewTracker()

	var refusedCalls atomic.Int32

	resolver := newTestGenerationResolver(t, Options{
		Host: testHostName,
		DecideName: func(string) (bool, string, string) {
			return false, testReasonDeny, blockedTestName
		},
		DecideAddr: allowEveryAddress,
		OnRefused: func(string, uint16, string, string) {
			refusedCalls.Add(1)
		},
	}, func(context.Context, string) (Selection, error) {
		return tracker.Select(blockedTestName)
	})

	query := queryMessage(t, blockedTestName, dns.TypeA)

	_, err := resolver.Resolve(t.Context(), stack.DNSQuery{
		Transport: testTransportUDP,
		Message:   query,
	})
	if !errors.Is(err, ErrResolverUnavailable) {
		t.Fatalf("Resolve() error = %v, want ErrResolverUnavailable", err)
	}

	if got := refusedCalls.Load(); got != 0 {
		t.Errorf("refused calls = %d, want 0", got)
	}
}

func TestResolverRetriesTruncatedUDPOverTCP(t *testing.T) {
	t.Parallel()

	var (
		udpQueries atomic.Int32
		tcpQueries atomic.Int32
	)

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.RecursionAvailable = true

		if writer.RemoteAddr().Network() == testTransportUDP {
			udpQueries.Add(1)

			response.Truncated = true
		} else {
			tcpQueries.Add(1)

			response.Answer = []dns.RR{aRecord("retry.test", "192.0.2.10", 120)}
		}

		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	resolver := newTestResolver(t, testOptions(upstream))
	response := resolveQuery(t, resolver, "retry.test", dns.TypeA)

	if response.Truncated {
		t.Fatal("response remains truncated after TCP retry")
	}

	if got := udpQueries.Load(); got != 1 {
		t.Errorf("UDP queries = %d, want 1", got)
	}

	if got := tcpQueries.Load(); got != 1 {
		t.Errorf("TCP queries = %d, want 1", got)
	}

	if !resolver.Bound("retry.test", netip.MustParseAddr("192.0.2.10")) {
		t.Error("served address is not bound")
	}
}

func TestResolverFollowsAliasChains(t *testing.T) {
	t.Parallel()

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.RecursionAvailable = true

		switch canonicalName(request.Question[0].Name) {
		case cnameTestName:
			response.Answer = []dns.RR{
				cnameRecord(cnameTestName, "target.test", 50),
				aRecord("target.test", "192.0.2.11", 30),
			}
		case dnameTestName:
			response.Answer = []dns.RR{
				dnameRecord("old.test", "new.test", 20),
				cnameRecord(dnameTestName, "host.new.test", 25),
				aRecord("host.new.test", "192.0.2.12", 10),
			}
		case svcbTestName:
			response.Answer = []dns.RR{
				httpsRecord(
					svcbTestName,
					0,
					"service.test",
					40,
				),
				httpsRecord(
					"service.test",
					1,
					".",
					15,
					&dns.SVCBIPv4Hint{Hint: []net.IP{net.ParseIP("192.0.2.13").To4()}},
				),
			}
		}

		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	resolver := newTestResolver(t, testOptions(upstream))
	tests := []struct {
		name      string
		qtype     uint16
		addr      netip.Addr
		boundName []string
	}{
		{
			name:      cnameTestName,
			qtype:     dns.TypeA,
			addr:      netip.MustParseAddr("192.0.2.11"),
			boundName: []string{cnameTestName, "target.test"},
		},
		{
			name:      dnameTestName,
			qtype:     dns.TypeA,
			addr:      netip.MustParseAddr("192.0.2.12"),
			boundName: []string{"host.new.test", dnameTestName},
		},
		{
			name:      svcbTestName,
			qtype:     dns.TypeHTTPS,
			addr:      netip.MustParseAddr("192.0.2.13"),
			boundName: []string{svcbTestName, "service.test"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			response := resolveQuery(t, resolver, test.name, test.qtype)
			if response.Rcode != dns.RcodeSuccess {
				t.Fatalf("rcode = %s, want NOERROR", dns.RcodeToString[response.Rcode])
			}

			if got := resolver.NamesFor(test.addr); !slices.Equal(got, test.boundName) {
				t.Errorf("NamesFor(%s) = %v, want %v", test.addr, got, test.boundName)
			}
		})
	}
}

func TestResolverRefusesDeniedAlias(t *testing.T) {
	t.Parallel()

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.Answer = []dns.RR{
			cnameRecord("allowed.test", "denied.test", 60),
			aRecord("denied.test", "192.0.2.14", 60),
		}
		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	opts := testOptions(upstream)
	opts.DecideName = func(name string) (bool, string, string) {
		if name == "denied.test" {
			return false, testReasonDeny, "denied.test"
		}

		return true, testReasonAllow, "allowed.test"
	}
	resolver := newTestResolver(t, opts)

	response := resolveQuery(t, resolver, "allowed.test", dns.TypeA)
	if response.Rcode != dns.RcodeRefused {
		t.Fatalf("rcode = %s, want REFUSED", dns.RcodeToString[response.Rcode])
	}

	if resolver.Bound("allowed.test", netip.MustParseAddr("192.0.2.14")) {
		t.Error("denied alias address was bound")
	}
}

func TestResolverStripsECHMandatoryAndSignature(t *testing.T) {
	t.Parallel()

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.AuthenticatedData = true
		response.Answer = []dns.RR{
			httpsRecord(
				"ech.test",
				1,
				".",
				60,
				&dns.SVCBMandatory{Code: []dns.SVCBKey{
					dns.SVCB_ALPN,
					dns.SVCB_ECHCONFIG,
				}},
				&dns.SVCBAlpn{Alpn: []string{"h2"}},
				&dns.SVCBECHConfig{ECH: []byte{0, 2, 0xfe, 0x0d}},
			),
			rrsigRecord("ech.test", dns.TypeHTTPS),
			rrsigRecord("ech.test", dns.TypeA),
		}
		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	resolver := newTestResolver(t, testOptions(upstream))
	response := resolveQuery(t, resolver, "ech.test", dns.TypeHTTPS)

	if response.AuthenticatedData {
		t.Error("AD is set after ECH rewrite")
	}

	var https *dns.HTTPS

	signatures := make(map[uint16]bool)

	for _, record := range response.Answer {
		switch typed := record.(type) {
		case *dns.HTTPS:
			https = typed
		case *dns.RRSIG:
			signatures[typed.TypeCovered] = true
		}
	}

	if https == nil {
		t.Fatal("HTTPS record is absent")
	}

	for _, value := range https.Value {
		if value.Key() == dns.SVCB_ECHCONFIG {
			t.Error("ECH parameter remains")
		}

		if mandatory, ok := value.(*dns.SVCBMandatory); ok &&
			slices.Contains(mandatory.Code, dns.SVCB_ECHCONFIG) {
			t.Error("mandatory still names ECH")
		}
	}

	if signatures[dns.TypeHTTPS] {
		t.Error("RRSIG over changed HTTPS RRset remains")
	}

	if !signatures[dns.TypeA] {
		t.Error("unrelated RRSIG was removed")
	}
}

func TestResolverIPOnlyExceptionRequiresAllAddresses(t *testing.T) {
	t.Parallel()

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.Answer = []dns.RR{
			aRecord("mixed.test", "192.0.2.20", 60),
			aRecord("mixed.test", "192.0.2.21", 60),
		}
		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	opts := testOptions(upstream)
	opts.DecideName = defaultDenyName
	opts.DecideAddr = func(addr netip.Addr) (bool, string, string) {
		if addr == netip.MustParseAddr("192.0.2.20") {
			return true, testReasonAllow, "192.0.2.20"
		}

		return false, testReasonDefault, ""
	}
	resolver := newTestResolver(t, opts)

	response := resolveQuery(t, resolver, "mixed.test", dns.TypeA)
	if response.Rcode != dns.RcodeRefused {
		t.Fatalf("rcode = %s, want REFUSED", dns.RcodeToString[response.Rcode])
	}

	if got := resolver.NamesFor(netip.MustParseAddr("192.0.2.20")); len(got) != 0 {
		t.Errorf("allowed part of refused mixed answer was bound to %v", got)
	}
}

func TestResolverIPOnlyExceptionAllowsEntireAddressSet(t *testing.T) {
	t.Parallel()

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.Answer = []dns.RR{
			aRecord("allowed-addresses.test", "192.0.2.22", 60),
			aRecord("allowed-addresses.test", "192.0.2.23", 60),
		}

		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	opts := testOptions(upstream)
	opts.DecideName = defaultDenyName
	opts.DecideAddr = allowEveryAddress
	resolver := newTestResolver(t, opts)

	response := resolveQuery(t, resolver, "allowed-addresses.test", dns.TypeA)
	if response.Rcode != dns.RcodeSuccess {
		t.Fatalf("rcode = %s, want NOERROR", dns.RcodeToString[response.Rcode])
	}

	for _, address := range []string{"192.0.2.22", "192.0.2.23"} {
		if !resolver.Bound("allowed-addresses.test", netip.MustParseAddr(address)) {
			t.Errorf("allowed address %s was not bound", address)
		}
	}
}

func TestResolverIPOnlyExceptionRequiresNonemptyAnswer(t *testing.T) {
	t.Parallel()

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	opts := testOptions(upstream)
	opts.DecideName = defaultDenyName
	resolver := newTestResolver(t, opts)

	response := resolveQuery(t, resolver, "empty.test", dns.TypeA)
	if response.Rcode != dns.RcodeRefused {
		t.Fatalf("rcode = %s, want REFUSED", dns.RcodeToString[response.Rcode])
	}
}

func TestResolverZeroTTLAndForgedAdditional(t *testing.T) {
	t.Parallel()

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)

		name := canonicalName(request.Question[0].Name)
		switch name {
		case "zero.test":
			response.Answer = []dns.RR{aRecord(name, "192.0.2.30", 0)}
		case "additional.test":
			response.Answer = []dns.RR{aRecord(name, "192.0.2.31", 60)}
			response.Extra = []dns.RR{aRecord(name, "198.51.100.31", 3600)}
		}

		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	resolver := newTestResolver(t, testOptions(upstream))

	_ = resolveQuery(t, resolver, "zero.test", dns.TypeA)
	if resolver.Bound("zero.test", netip.MustParseAddr("192.0.2.30")) {
		t.Error("zero-TTL answer was bound")
	}

	_ = resolveQuery(t, resolver, "additional.test", dns.TypeA)
	if !resolver.Bound("additional.test", netip.MustParseAddr("192.0.2.31")) {
		t.Error("answer address was not bound")
	}

	if resolver.Bound("additional.test", netip.MustParseAddr("198.51.100.31")) {
		t.Error("forged additional address was bound")
	}
}

func TestResolverBindingUsesMinimumChainTTL(t *testing.T) {
	t.Parallel()

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.Answer = []dns.RR{
			cnameRecord("ttl.test", "ttl-target.test", 60),
			aRecord("ttl-target.test", "192.0.2.24", 10),
		}

		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	now := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)
	opts := testOptions(upstream)
	opts.Clock = func() time.Time { return now }
	resolver := newTestResolver(t, opts)
	addr := netip.MustParseAddr("192.0.2.24")

	_ = resolveQuery(t, resolver, "ttl.test", dns.TypeA)
	now = now.Add(9 * time.Second)

	if !resolver.Bound("ttl.test", addr) {
		t.Fatal("binding expired before minimum chain TTL")
	}

	now = now.Add(time.Second)

	if resolver.Bound("ttl.test", addr) {
		t.Error("binding survived beyond minimum chain TTL")
	}
}

func TestResolverSharedAddressKeepsBothNames(t *testing.T) {
	t.Parallel()

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.Answer = []dns.RR{
			aRecord(request.Question[0].Name, "192.0.2.40", 60),
		}
		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	resolver := newTestResolver(t, testOptions(upstream))
	_ = resolveQuery(t, resolver, "one.test", dns.TypeA)
	_ = resolveQuery(t, resolver, "two.test", dns.TypeA)

	addr := netip.MustParseAddr("192.0.2.40")

	want := []string{"one.test", "two.test"}
	if got := resolver.NamesFor(addr); !slices.Equal(got, want) {
		t.Errorf("NamesFor(%s) = %v, want %v", addr, got, want)
	}
}

func TestResolverNeverBindsTruncatedTCPResponse(t *testing.T) {
	t.Parallel()

	upstream := startRealDNSServer(t, dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.Truncated = true
		response.Answer = []dns.RR{aRecord("truncated.test", "192.0.2.50", 60)}
		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	resolver := newTestResolver(t, testOptions(upstream))
	request := queryMessage(t, "truncated.test", dns.TypeA)

	_, err := resolver.Resolve(t.Context(), stack.DNSQuery{
		Transport: testTransportUDP,
		Message:   request,
	})
	if !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("Resolve() error = %v, want ErrInvalidResponse", err)
	}

	if resolver.Bound("truncated.test", netip.MustParseAddr("192.0.2.50")) {
		t.Error("truncated answer was bound")
	}
}

func TestResolverSwitchesEffectiveOverrideGeneration(t *testing.T) {
	t.Parallel()

	const name = "override-generation.test"

	firstAddr := netip.MustParseAddr("192.0.2.52")
	secondAddr := netip.MustParseAddr("192.0.2.53")

	var firstQueries atomic.Int32

	firstUpstream := startRealDNSServer(t, dns.HandlerFunc(func(
		writer dns.ResponseWriter,
		request *dns.Msg,
	) {
		firstQueries.Add(1)

		response := new(dns.Msg)
		response.SetReply(request)
		response.Answer = []dns.RR{aRecord(name, firstAddr.String(), 60)}
		_ = writer.WriteMsg(response)
	}))

	var secondQueries atomic.Int32

	secondUpstream := startRealDNSServer(t, dns.HandlerFunc(func(
		writer dns.ResponseWriter,
		request *dns.Msg,
	) {
		secondQueries.Add(1)

		response := new(dns.Msg)
		response.SetReply(request)
		response.Answer = []dns.RR{aRecord(name, secondAddr.String(), 60)}
		_ = writer.WriteMsg(response)
	}))

	tracker := NewTracker()

	_, _, err := tracker.Update(Configuration{
		Default:     []netip.AddrPort{firstUpstream},
		Scoped:      nil,
		Override:    nil,
		OverrideSet: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	opts := testOptions(firstUpstream)
	opts.Upstreams = nil
	resolver := newTestGenerationResolver(t, opts, func(
		context.Context,
		string,
	) (Selection, error) {
		return tracker.Select(name)
	})

	firstResponse := resolveQuery(t, resolver, name, dns.TypeA)
	assertAResponse(t, firstResponse, firstAddr)

	generation, changed, err := tracker.Update(Configuration{
		Default:     []netip.AddrPort{firstUpstream},
		Scoped:      nil,
		Override:    []netip.AddrPort{secondUpstream},
		OverrideSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if !changed {
		t.Fatal("override update did not advance the resolver generation")
	}

	if generation != 2 {
		t.Errorf("override generation = %d, want 2", generation)
	}

	if resolver.Bound(name, firstAddr) {
		t.Error("old generation binding remained usable after override update")
	}

	secondResponse := resolveQuery(t, resolver, name, dns.TypeA)
	assertAResponse(t, secondResponse, secondAddr)

	if firstQueries.Load() != 1 {
		t.Errorf("first upstream queries = %d, want 1", firstQueries.Load())
	}

	if secondQueries.Load() != 1 {
		t.Errorf("second upstream queries = %d, want 1", secondQueries.Load())
	}

	if !resolver.Bound(name, secondAddr) {
		t.Error("new override generation address was not bound")
	}
}

func TestResolverEmptyAndUnavailableStateInvalidateBindings(t *testing.T) {
	t.Parallel()

	const name = "availability-generation.test"

	addr := netip.MustParseAddr("192.0.2.54")
	upstream := startRealDNSServer(t, dns.HandlerFunc(func(
		writer dns.ResponseWriter,
		request *dns.Msg,
	) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.Answer = []dns.RR{aRecord(name, addr.String(), 60)}
		_ = writer.WriteMsg(response)
	}))

	tracker := NewTracker()

	_, _, err := tracker.Update(Configuration{
		Default:     []netip.AddrPort{upstream},
		Scoped:      nil,
		Override:    nil,
		OverrideSet: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	opts := testOptions(upstream)
	opts.Upstreams = nil
	resolver := newTestGenerationResolver(t, opts, func(
		context.Context,
		string,
	) (Selection, error) {
		return tracker.Select(name)
	})

	resolveQuery(t, resolver, name, dns.TypeA)

	if !resolver.Bound(name, addr) {
		t.Fatal("initial answer was not bound")
	}

	generation, _, err := tracker.Update(Configuration{})
	if err != nil {
		t.Fatal(err)
	}

	if resolver.Bound(name, addr) {
		t.Error("empty resolver generation left the old binding usable")
	}

	query := queryMessage(t, name, dns.TypeA)

	_, err = resolver.Resolve(t.Context(), stack.DNSQuery{
		Transport: testTransportUDP,
		Message:   query,
	})
	if !errors.Is(err, ErrNoUpstreams) {
		t.Fatalf("Resolve() error = %v, want ErrNoUpstreams", err)
	}

	if got := resolver.Generation(); got != generation {
		t.Errorf("resolver generation = %d, want %d", got, generation)
	}

	generation, _, err = tracker.MarkUnavailable()
	if err != nil {
		t.Fatal(err)
	}

	_, err = resolver.Resolve(t.Context(), stack.DNSQuery{
		Transport: testTransportUDP,
		Message:   query,
	})
	if !errors.Is(err, ErrResolverUnavailable) {
		t.Fatalf("Resolve() error = %v, want ErrResolverUnavailable", err)
	}

	if got := resolver.Generation(); got != generation {
		t.Errorf("resolver generation = %d, want %d", got, generation)
	}
}

func TestResolverRejectsReplyFromOldGeneration(t *testing.T) {
	t.Parallel()

	queryStarted := make(chan struct{})
	releaseReply := make(chan struct{})
	upstream := startRealDNSServer(t, dns.HandlerFunc(func(
		writer dns.ResponseWriter,
		request *dns.Msg,
	) {
		select {
		case <-queryStarted:
		default:
			close(queryStarted)
		}

		<-releaseReply

		response := new(dns.Msg)
		response.SetReply(request)
		response.Answer = []dns.RR{
			aRecord("generation.test", "192.0.2.51", 60),
		}
		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	tracker := NewTracker()

	_, _, err := tracker.Update(Configuration{
		Default:     []netip.AddrPort{upstream},
		Scoped:      nil,
		Override:    nil,
		OverrideSet: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	opts := testOptions(upstream)
	opts.Upstreams = nil
	resolver := newTestGenerationResolver(t, opts, func(
		context.Context,
		string,
	) (Selection, error) {
		return tracker.Select("generation.test")
	})
	result := make(chan error, 1)
	query := queryMessage(t, "generation.test", dns.TypeA)

	go func() {
		_, err := resolver.Resolve(t.Context(), stack.DNSQuery{
			Transport: testTransportUDP,
			Message:   query,
		})
		result <- err
	}()

	select {
	case <-queryStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for DNS query")
	}

	generation, changed, err := tracker.Update(Configuration{
		Default:     nil,
		Scoped:      nil,
		Override:    []netip.AddrPort{upstream},
		OverrideSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if generation != 2 || !changed {
		t.Fatalf("override update = (%d, %t), want (2, true)", generation, changed)
	}

	close(releaseReply)

	select {
	case err := <-result:
		if !errors.Is(err, ErrGenerationChanged) {
			t.Fatalf("Resolve() error = %v, want ErrGenerationChanged", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for DNS result")
	}

	if resolver.Bound("generation.test", netip.MustParseAddr("192.0.2.51")) {
		t.Error("reply from old resolver generation populated bindings")
	}

	if got := resolver.Generation(); got != 2 {
		t.Errorf("resolver generation = %d, want 2", got)
	}

	if resolver.Refresh(1) {
		t.Error("Refresh(1) accepted a stale generation")
	}

	if resolver.Refresh(0) {
		t.Error("Refresh(0) downgraded a generation-aware resolver to legacy mode")
	}
}

func TestResolverRejectsRefusalFromOldGeneration(t *testing.T) {
	t.Parallel()

	const name = "refused-generation.test"

	queryStarted := make(chan struct{})
	releaseReply := make(chan struct{})
	upstream := startRealDNSServer(t, dns.HandlerFunc(func(
		writer dns.ResponseWriter,
		request *dns.Msg,
	) {
		select {
		case <-queryStarted:
		default:
			close(queryStarted)
		}

		<-releaseReply

		response := new(dns.Msg)
		response.SetReply(request)
		response.Answer = []dns.RR{aRecord(name, "192.0.2.55", 60)}
		_ = writer.WriteMsg(response) // A canceled test client needs no server-side retry.
	}))

	tracker := NewTracker()

	_, _, err := tracker.Update(Configuration{
		Default:     []netip.AddrPort{upstream},
		Scoped:      nil,
		Override:    nil,
		OverrideSet: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	var refusedCalls atomic.Int32

	opts := testOptions(upstream)
	opts.Upstreams = nil
	opts.DecideAddr = func(netip.Addr) (bool, string, string) {
		return false, testReasonDeny, "deny refused generation"
	}
	opts.OnRefused = func(string, uint16, string, string) {
		refusedCalls.Add(1)
	}
	resolver := newTestGenerationResolver(t, opts, func(
		context.Context,
		string,
	) (Selection, error) {
		return tracker.Select(name)
	})
	result := make(chan error, 1)
	query := queryMessage(t, name, dns.TypeA)

	go func() {
		_, err := resolver.Resolve(t.Context(), stack.DNSQuery{
			Transport: testTransportUDP,
			Message:   query,
		})
		result <- err
	}()

	select {
	case <-queryStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for DNS query")
	}

	_, _, err = tracker.Update(Configuration{
		Default:     nil,
		Scoped:      nil,
		Override:    []netip.AddrPort{upstream},
		OverrideSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	close(releaseReply)

	select {
	case err := <-result:
		if !errors.Is(err, ErrGenerationChanged) {
			t.Fatalf("Resolve() error = %v, want ErrGenerationChanged", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for DNS result")
	}

	if got := refusedCalls.Load(); got != 0 {
		t.Errorf("refused calls = %d, want 0", got)
	}
}

func assertAResponse(t *testing.T, response *dns.Msg, want netip.Addr) {
	t.Helper()

	if len(response.Answer) != 1 {
		t.Fatalf("answer count = %d, want 1", len(response.Answer))
	}

	record, ok := response.Answer[0].(*dns.A)
	if !ok {
		t.Fatalf("answer type = %T, want *dns.A", response.Answer[0])
	}

	got, ok := netip.AddrFromSlice(record.A)
	if !ok {
		t.Fatalf("answer address = %v, want %s", record.A, want)
	}

	if got.Unmap() != want {
		t.Errorf("answer address = %s, want %s", got.Unmap(), want)
	}
}

func TestBindingStoreExpiryCapAndFlush(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)
	store := newBindingStore(func() time.Time { return now }, 4)
	addr := netip.MustParseAddr("192.0.2.60")

	store.add([]string{"short.test"}, []netip.Addr{addr}, 10*time.Second)
	store.add([]string{"capped.test"}, []netip.Addr{addr}, 2*time.Hour)

	if !store.bound("short.test", addr) || !store.bound("capped.test", addr) {
		t.Fatal("fresh bindings are absent")
	}

	now = now.Add(10 * time.Second)

	if store.bound("short.test", addr) {
		t.Error("binding remains at its expiry time")
	}

	if !store.bound("capped.test", addr) {
		t.Error("capped binding expired too early")
	}

	now = now.Add(59*time.Minute + 50*time.Second)

	if store.bound("capped.test", addr) {
		t.Error("binding exceeded the one-hour cap")
	}

	store.add([]string{"flush.test"}, []netip.Addr{addr}, time.Minute)
	store.flush()

	if store.bound("flush.test", addr) {
		t.Error("binding remains after flush")
	}
}

func TestBindingStoreEvictsLeastRecentlyUsed(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)
	store := newBindingStore(func() time.Time { return now }, 2)
	addr := netip.MustParseAddr("192.0.2.61")

	store.add([]string{"one.test"}, []netip.Addr{addr}, time.Minute)
	store.add([]string{"two.test"}, []netip.Addr{addr}, time.Minute)

	if !store.bound("one.test", addr) {
		t.Fatal("first binding is absent")
	}

	store.add([]string{"three.test"}, []netip.Addr{addr}, time.Minute)

	if store.bound("two.test", addr) {
		t.Error("least recently used binding was not evicted")
	}

	if !store.bound("one.test", addr) || !store.bound("three.test", addr) {
		t.Error("recent bindings were evicted")
	}

	if got := len(store.entries); got > 2 {
		t.Errorf("binding store size = %d, want at most 2", got)
	}
}

func newTestResolver(t *testing.T, opts Options) *Resolver {
	t.Helper()

	resolver, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}

	return resolver
}

func newTestGenerationResolver(
	t *testing.T,
	opts Options,
	selectUpstreams func(context.Context, string) (Selection, error),
) *Resolver {
	t.Helper()

	resolver, err := NewWithSelector(opts, selectUpstreams)
	if err != nil {
		t.Fatal(err)
	}

	return resolver
}

func testOptions(upstream netip.AddrPort) Options {
	return Options{
		Host: testHostName,
		DecideName: func(string) (bool, string, string) {
			return true, testReasonAllow, "*.test"
		},
		DecideAddr: func(netip.Addr) (bool, string, string) {
			return false, testReasonDefault, ""
		},
		Upstreams: func(context.Context, string) ([]netip.AddrPort, error) {
			return []netip.AddrPort{upstream}, nil
		},
	}
}

func defaultDenyName(string) (bool, string, string) {
	return false, testReasonDefault, ""
}

func allowEveryAddress(netip.Addr) (bool, string, string) {
	return true, testReasonAllow, "0.0.0.0/0"
}

func resolveQuery(t *testing.T, resolver *Resolver, name string, qtype uint16) *dns.Msg {
	t.Helper()

	wire, err := resolver.Resolve(t.Context(), stack.DNSQuery{
		Transport: testTransportUDP,
		Message:   queryMessage(t, name, qtype),
	})
	if err != nil {
		t.Fatal(err)
	}

	response := new(dns.Msg)
	if err := response.Unpack(wire); err != nil {
		t.Fatal(err)
	}

	return response
}

func queryMessage(t *testing.T, name string, qtype uint16) []byte {
	t.Helper()

	request := new(dns.Msg)
	request.SetQuestion(dns.Fqdn(name), qtype)
	request.RecursionDesired = true

	wire, err := request.Pack()
	if err != nil {
		t.Fatal(err)
	}

	return wire
}

func TestRealDNSServerShutdownWithoutQueries(t *testing.T) {
	t.Parallel()

	startRealDNSServer(t, dns.HandlerFunc(func(dns.ResponseWriter, *dns.Msg) {}))
}

func TestRealDNSServerStartupFailure(t *testing.T) {
	t.Parallel()

	startRealDNSServer(t, dns.HandlerFunc(func(dns.ResponseWriter, *dns.Msg) {}))

	result := make(chan error, 1)
	go func() {
		result <- serveRealDNSServer(t, &dns.Server{})
	}()

	select {
	case err := <-result:
		if err == nil {
			t.Fatal("server without listeners started successfully")
		}
	case <-time.After(time.Second):
		t.Fatal("server startup did not return its activation error")
	}
}

func startRealDNSServer(t *testing.T, handler dns.Handler) netip.AddrPort {
	t.Helper()

	tcpListener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}

	port := tcpListener.Addr().(*net.TCPAddr).Port

	udpConnection, err := net.ListenUDP(
		"udp4",
		&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port},
	)
	if err != nil {
		_ = tcpListener.Close()

		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = tcpListener.Close()   // Shutdown normally closes the sockets.
		_ = udpConnection.Close() // Also close sockets when activation fails.
	})

	if err := serveRealDNSServer(t, &dns.Server{Listener: tcpListener, Handler: handler}); err != nil {
		t.Fatal(err)
	}

	if err := serveRealDNSServer(t, &dns.Server{PacketConn: udpConnection, Handler: handler}); err != nil {
		t.Fatal(err)
	}

	return netip.MustParseAddrPort(tcpListener.Addr().String())
}

func serveRealDNSServer(t *testing.T, server *dns.Server) error {
	t.Helper()

	started := make(chan struct{})
	server.NotifyStartedFunc = func() { close(started) }

	serverErrors := make(chan error, 1)
	go func() {
		serverErrors <- server.ActivateAndServe()
	}()

	select {
	case <-started:
	case err := <-serverErrors:
		return err
	}

	t.Cleanup(func() {
		if err := server.Shutdown(); err != nil {
			t.Errorf("shut down DNS server: %v", err)
		}

		if err := <-serverErrors; err != nil {
			t.Errorf("serve DNS: %v", err)
		}
	})

	return nil
}

func aRecord(name, address string, ttl uint32) *dns.A {
	return &dns.A{
		Hdr: dns.RR_Header{
			Name:   dns.Fqdn(name),
			Rrtype: dns.TypeA,
			Class:  dns.ClassINET,
			Ttl:    ttl,
		},
		A: net.ParseIP(address).To4(),
	}
}

func cnameRecord(name, target string, ttl uint32) *dns.CNAME {
	return &dns.CNAME{
		Hdr: dns.RR_Header{
			Name:   dns.Fqdn(name),
			Rrtype: dns.TypeCNAME,
			Class:  dns.ClassINET,
			Ttl:    ttl,
		},
		Target: dns.Fqdn(target),
	}
}

func dnameRecord(name, target string, ttl uint32) *dns.DNAME {
	return &dns.DNAME{
		Hdr: dns.RR_Header{
			Name:   dns.Fqdn(name),
			Rrtype: dns.TypeDNAME,
			Class:  dns.ClassINET,
			Ttl:    ttl,
		},
		Target: dns.Fqdn(target),
	}
}

func httpsRecord(
	name string,
	priority uint16,
	target string,
	ttl uint32,
	values ...dns.SVCBKeyValue,
) *dns.HTTPS {
	return &dns.HTTPS{
		Hdr: dns.RR_Header{
			Name:   dns.Fqdn(name),
			Rrtype: dns.TypeHTTPS,
			Class:  dns.ClassINET,
			Ttl:    ttl,
		},
		Priority: priority,
		Target:   dns.Fqdn(target),
		Value:    values,
	}
}

func rrsigRecord(name string, covered uint16) *dns.RRSIG {
	return &dns.RRSIG{
		Hdr: dns.RR_Header{
			Name:   dns.Fqdn(name),
			Rrtype: dns.TypeRRSIG,
			Class:  dns.ClassINET,
			Ttl:    60,
		},
		TypeCovered: covered,
		Algorithm:   dns.RSASHA256,
		Labels:      2,
		OrigTtl:     60,
		Expiration:  uint32(time.Now().Add(time.Hour).Unix()),
		Inception:   uint32(time.Now().Add(-time.Hour).Unix()),
		KeyTag:      1,
		SignerName:  dns.Fqdn(name),
		Signature:   "AA==",
	}
}
