package flows_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/egress/policy"
	"github.com/albertsko/sbxr/internal/host/network/flows"
	"github.com/albertsko/sbxr/internal/host/network/resolver"
	"github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/miekg/dns"
)

const (
	flowTestTimeout = 5 * time.Second
	testHostName    = "dev"
	verifiedName    = "verified.test"
)

func TestHandlerRelaysHTTPWithResolverVerifiedName(t *testing.T) {
	t.Parallel()

	target, dst := startHTTPFixture(t)
	compiled := compilePolicy(t, []string{verifiedName})
	resolver := startResolver(t, compiled, dst.Addr())
	bindName(t, resolver, verifiedName)

	events := make(chan flows.Event, 1)

	handler, err := flows.New(flows.Options{
		Host:                  testHostName,
		Dialer:                &net.Dialer{},
		Policy:                compiled,
		Bound:                 resolver.Bound,
		NamesFor:              resolver.NamesFor,
		OnDecision:            func(event flows.Event) { events <- event },
		ClassificationTimeout: flowTestTimeout,
		DialTimeout:           flowTestTimeout,
		UDPIdleTimeout:        flowTestTimeout,
	})
	if err != nil {
		t.Fatal(err)
	}

	client, handled := startGuestFlow(t, handler, dst)

	request := "GET /ok HTTP/1.1\r\nHost: " + verifiedName + "\r\nConnection: close\r\n\r\n"
	if _, err := io.WriteString(client, request); err != nil {
		t.Fatal(err)
	}

	response, err := io.ReadAll(client)
	if err != nil {
		t.Fatal(err)
	}

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(response), "200 OK") || !strings.Contains(string(response), "fixture-ok") {
		t.Fatalf("HTTP response = %q", response)
	}

	select {
	case err := <-handled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(flowTestTimeout):
		t.Fatal("timed out waiting for flow handler")
	}

	select {
	case event := <-events:
		if event.Decision.Verdict != policy.VerdictAllow ||
			event.Name != verifiedName ||
			event.NameSource != "host" {
			t.Fatalf("flow event = %+v", event)
		}
	case <-time.After(flowTestTimeout):
		t.Fatal("timed out waiting for flow event")
	}

	select {
	case err := <-target:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(flowTestTimeout):
		t.Fatal("timed out waiting for HTTP fixture")
	}
}

func TestHandlerReturnsForbiddenForUnboundHTTPName(t *testing.T) {
	t.Parallel()

	_, dst := startHTTPFixture(t)
	compiled := compilePolicy(t, []string{"forged.test"})
	resolver := startResolver(t, compiled, dst.Addr())

	events := make(chan flows.Event, 1)

	handler, err := flows.New(flows.Options{
		Host:                  testHostName,
		Dialer:                &net.Dialer{},
		Policy:                compiled,
		Bound:                 resolver.Bound,
		NamesFor:              resolver.NamesFor,
		OnDecision:            func(event flows.Event) { events <- event },
		ClassificationTimeout: flowTestTimeout,
		DialTimeout:           flowTestTimeout,
		UDPIdleTimeout:        flowTestTimeout,
	})
	if err != nil {
		t.Fatal(err)
	}

	client, handled := startGuestFlow(t, handler, dst)

	request := "GET / HTTP/1.1\r\nHost: forged.test\r\nConnection: close\r\n\r\n"
	if _, err := io.WriteString(client, request); err != nil {
		t.Fatal(err)
	}

	response, err := io.ReadAll(client)
	if err != nil {
		t.Fatal(err)
	}

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}

	body := string(response)
	for _, want := range []string{
		"403 Forbidden",
		"host dev",
		dst.String(),
		"unclassified",
		"sbxr egress allow",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("HTTP denial does not contain %q: %q", want, body)
		}
	}

	select {
	case err := <-handled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(flowTestTimeout):
		t.Fatal("timed out waiting for flow handler")
	}

	select {
	case event := <-events:
		if event.Decision.Reason != policy.ReasonUnclassified ||
			event.Name != "forged.test" ||
			event.NameSource != "host" {
			t.Fatalf("flow event = %+v", event)
		}
	case <-time.After(flowTestTimeout):
		t.Fatal("timed out waiting for flow event")
	}
}

func TestHandlerRechecksHTTPKeepAliveRequests(t *testing.T) {
	t.Parallel()

	const keepAlivePause = 100 * time.Millisecond

	target, dst := startKeepAliveHTTPFixture(t)
	compiled := compilePolicy(t, []string{verifiedName})
	resolver := startResolver(t, compiled, dst.Addr())
	bindName(t, resolver, verifiedName)

	events := make(chan flows.Event, 2)

	handler, err := flows.New(flows.Options{
		Host:                  testHostName,
		Dialer:                &net.Dialer{},
		Policy:                compiled,
		Bound:                 resolver.Bound,
		NamesFor:              resolver.NamesFor,
		OnDecision:            func(event flows.Event) { events <- event },
		ClassificationTimeout: keepAlivePause / 2,
		DialTimeout:           flowTestTimeout,
		UDPIdleTimeout:        flowTestTimeout,
	})
	if err != nil {
		t.Fatal(err)
	}

	client, handled := startGuestFlow(t, handler, dst)
	reader := bufio.NewReader(client)

	if _, err := io.WriteString(
		client,
		"GET /one HTTP/1.1\r\nHost: "+verifiedName+"\r\n\r\n",
	); err != nil {
		t.Fatal(err)
	}

	first, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}

	firstBody, err := io.ReadAll(first.Body)
	if err != nil {
		t.Fatal(err)
	}

	if err := first.Body.Close(); err != nil {
		t.Fatal(err)
	}

	if first.StatusCode != http.StatusOK || string(firstBody) != "first-ok" {
		t.Fatalf("first response = %s %q", first.Status, firstBody)
	}

	time.Sleep(keepAlivePause)

	if _, err := io.WriteString(
		client,
		"GET /two HTTP/1.1\r\nHost: forged.test\r\nConnection: close\r\n\r\n",
	); err != nil {
		t.Fatal(err)
	}

	second, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}

	secondBody, err := io.ReadAll(second.Body)
	if err != nil {
		t.Fatal(err)
	}

	if err := second.Body.Close(); err != nil {
		t.Fatal(err)
	}

	if second.StatusCode != http.StatusForbidden ||
		!strings.Contains(string(secondBody), "unclassified") {
		t.Fatalf("second response = %s %q", second.Status, secondBody)
	}

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-handled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(flowTestTimeout):
		t.Fatal("timed out waiting for flow handler")
	}

	firstEvent := <-events

	secondEvent := <-events
	if firstEvent.Decision.Verdict != policy.VerdictAllow ||
		secondEvent.Decision.Reason != policy.ReasonUnclassified {
		t.Fatalf("flow events = %+v, %+v", firstEvent, secondEvent)
	}

	select {
	case err := <-target:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(flowTestTimeout):
		t.Fatal("timed out waiting for keep-alive HTTP fixture")
	}
}

func TestHandlerResetsOpenFlowOnPolicyChange(t *testing.T) {
	t.Parallel()

	target, dst := startKeepAliveHTTPFixture(t)
	compiled := compilePolicy(t, []string{dst.Addr().String()})
	resolver := startResolver(t, compiled, dst.Addr())

	events := make(chan flows.Event, 2)

	handler, err := flows.New(flows.Options{
		Host:                  testHostName,
		Dialer:                &net.Dialer{},
		Policy:                compiled,
		Bound:                 resolver.Bound,
		NamesFor:              resolver.NamesFor,
		OnDecision:            func(event flows.Event) { events <- event },
		ClassificationTimeout: flowTestTimeout,
		DialTimeout:           flowTestTimeout,
		UDPIdleTimeout:        flowTestTimeout,
	})
	if err != nil {
		t.Fatal(err)
	}

	client, handled := startGuestFlow(t, handler, dst)
	reader := bufio.NewReader(client)

	if _, err := io.WriteString(
		client,
		"GET /one HTTP/1.1\r\nHost: "+verifiedName+"\r\n\r\n",
	); err != nil {
		t.Fatal(err)
	}

	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}

	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}

	handler.UpdatePolicy(policy.Closed(2))

	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("open flow remained readable after closed policy was applied")
	}

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-handled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(flowTestTimeout):
		t.Fatal("timed out waiting for reset flow handler")
	}

	allowed := <-events
	denied := <-events

	if allowed.Decision.Verdict != policy.VerdictAllow ||
		denied.Decision.Reason != policy.ReasonConfigClosed ||
		denied.Decision.Generation != 2 {
		t.Fatalf("flow events = %+v, %+v", allowed, denied)
	}

	select {
	case err := <-target:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(flowTestTimeout):
		t.Fatal("timed out waiting for reset HTTP fixture")
	}
}

func compilePolicy(t *testing.T, allow []string) *policy.Policy {
	t.Helper()

	compiled, err := policy.Compile(policy.Options{
		Allow:      allow,
		Deny:       nil,
		FixedDeny:  nil,
		Generation: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	return compiled
}

func startResolver(t *testing.T, compiled *policy.Policy, answer netip.Addr) *resolver.Resolver {
	t.Helper()

	var listenConfig net.ListenConfig

	packet, err := listenConfig.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	mux := dns.NewServeMux()
	mux.HandleFunc(".", func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)

		response.Authoritative = true
		if len(request.Question) == 1 && request.Question[0].Qtype == dns.TypeA {
			response.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{
					Name:   request.Question[0].Name,
					Rrtype: dns.TypeA,
					Class:  dns.ClassINET,
					Ttl:    60,
				},
				A: answer.AsSlice(),
			}}
		}

		if err := writer.WriteMsg(response); err != nil {
			t.Errorf("write DNS response: %v", err)
		}
	})

	server := &dns.Server{PacketConn: packet, Handler: mux}

	done := make(chan error, 1)
	go func() {
		done <- server.ActivateAndServe()
	}()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), flowTestTimeout)
		defer cancel()

		if err := server.ShutdownContext(ctx); err != nil {
			t.Errorf("shut down DNS server: %v", err)
		}

		if err := <-done; err != nil && !errorsIsServerClosed(err) {
			t.Errorf("serve DNS: %v", err)
		}
	})

	upstream := netip.MustParseAddrPort(packet.LocalAddr().String())

	instance, err := resolver.New(resolver.Options{
		Host: testHostName,
		DecideName: func(name string) (bool, string, string) {
			decision := compiled.Name(name)
			return decision.Verdict == policy.VerdictAllow, decision.Reason.String(), decision.Rule
		},
		DecideAddr: func(addr netip.Addr) (bool, string, string) {
			decision := compiled.Addr(netip.AddrPortFrom(addr, 0))
			return decision.Verdict == policy.VerdictAllow, decision.Reason.String(), decision.Rule
		},
		Upstreams: func(context.Context, string) ([]netip.AddrPort, error) {
			return []netip.AddrPort{upstream}, nil
		},
		OnRefused: nil,
		Clock:     nil,
		Logger:    nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	return instance
}

func bindName(t *testing.T, instance *resolver.Resolver, name string) {
	t.Helper()

	query := new(dns.Msg)
	query.SetQuestion(dns.Fqdn(name), dns.TypeA)

	wire, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := instance.Resolve(t.Context(), stack.DNSQuery{
		Transport:   "udp",
		Destination: netip.MustParseAddrPort("10.200.0.1:53"),
		Message:     wire,
	}); err != nil {
		t.Fatal(err)
	}
}

func startHTTPFixture(t *testing.T) (<-chan error, netip.AddrPort) {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = listener.Close()
	})

	done := make(chan error, 1)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()

		if err := conn.SetDeadline(time.Now().Add(flowTestTimeout)); err != nil {
			done <- err
			return
		}

		buffer := make([]byte, 4096)

		n, err := conn.Read(buffer)
		if err != nil {
			done <- err
			return
		}

		if !strings.Contains(string(buffer[:n]), "Host: "+verifiedName) {
			done <- fmt.Errorf("fixture request = %q", buffer[:n])
			return
		}

		_, err = io.WriteString(
			conn,
			"HTTP/1.1 200 OK\r\nContent-Length: 10\r\nConnection: close\r\n\r\nfixture-ok",
		)
		done <- err
	}()

	return done, netip.MustParseAddrPort(listener.Addr().String())
}

func startKeepAliveHTTPFixture(t *testing.T) (<-chan error, netip.AddrPort) {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = listener.Close()
	})

	done := make(chan error, 1)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()

		if err := conn.SetDeadline(time.Now().Add(flowTestTimeout)); err != nil {
			done <- err
			return
		}

		reader := bufio.NewReader(conn)

		request, err := http.ReadRequest(reader)
		if err != nil {
			done <- err
			return
		}

		if request.Host != verifiedName || request.URL.Path != "/one" {
			done <- fmt.Errorf("first fixture request = %s %s", request.Host, request.URL.Path)
			return
		}

		if _, err := io.WriteString(
			conn,
			"HTTP/1.1 200 OK\r\nContent-Length: 8\r\n\r\nfirst-ok",
		); err != nil {
			done <- err
			return
		}

		_, err = http.ReadRequest(reader)
		if err == nil {
			done <- errors.New("forged keep-alive request reached fixture")
			return
		}

		if !errorsIsServerClosed(err) && !errors.Is(err, io.EOF) {
			done <- fmt.Errorf("forged keep-alive request reached fixture: %w", err)
			return
		}

		done <- nil
	}()

	return done, netip.MustParseAddrPort(listener.Addr().String())
}

func startGuestFlow(
	t *testing.T,
	handler *flows.Handler,
	dst netip.AddrPort,
) (net.Conn, <-chan error) {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = listener.Close()
	})

	handled := make(chan error, 1)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			handled <- err
			return
		}
		defer conn.Close()

		handled <- handler.HandleTCP(t.Context(), conn, dst, func() {
			_ = conn.Close()
		})
	}()

	client, err := (&net.Dialer{}).DialContext(t.Context(), "tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	if err := client.SetDeadline(time.Now().Add(flowTestTimeout)); err != nil {
		t.Fatal(err)
	}

	return client, handled
}

func errorsIsServerClosed(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "closed")
}
