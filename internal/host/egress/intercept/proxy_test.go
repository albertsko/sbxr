//nolint:goconst,paralleltest // Real socket tests run serially to keep security timeouts deterministic.
package intercept

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

type testCertificateAuthority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

type recordedRequest struct {
	path   string
	proto  string
	header http.Header
}

type proxyFixture struct {
	proxy           *Proxy
	listener        net.Listener
	upstream        *httptest.Server
	flow            Flow
	downstreamRoots *x509.CertPool
	accepted        atomic.Int64
	upstreamCount   atomic.Int64
	records         chan recordedRequest
	serveErrors     chan error
	events          chan Event

	mu        sync.Mutex
	managed   map[string]string
	sourceErr error
	begin     func(context.Context, Flow) (context.Context, func(), error)
}

func TestProxyH1KeepAliveReplacesManagedHeaders(t *testing.T) {
	fixture := newProxyFixture(t, nil, nil)
	fixture.setManaged(map[string]string{
		"Authorization": "Bearer server-value",
		"X-API-Key":     "server-key",
	})
	conn := fixture.dialTLS(t, "http/1.1")
	reader := bufio.NewReader(conn)

	for requestNumber := range 2 {
		request := "GET /request HTTP/1.1\r\n" +
			"Host: credential.test\r\n" +
			"Authorization: guest-one\r\n" +
			"Authorization: guest-two\r\n" +
			"X-API-Key: guest-key\r\n" +
			"X-Request: " + string(rune('0'+requestNumber)) + "\r\n\r\n"
		if _, err := io.WriteString(conn, request); err != nil {
			t.Fatal(err)
		}

		response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf(
				"read response %d: %v (upstream requests %d, events %v)",
				requestNumber,
				err,
				fixture.upstreamCount.Load(),
				drainEvents(fixture.events),
			)
		}

		if response.StatusCode != http.StatusOK {
			t.Errorf("response status = %d, want %d", response.StatusCode, http.StatusOK)
		}

		if response.Close {
			t.Errorf("response requested connection close: headers %v", response.Header)
		}

		if _, err := io.Copy(io.Discard, response.Body); err != nil {
			t.Fatal(err)
		}

		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}

		record := fixture.nextRecord(t)
		if got := record.header.Values("Authorization"); len(got) != 1 || got[0] != "Bearer server-value" {
			t.Errorf("Authorization = %q, want one managed value", got)
		}

		if got := record.header.Values("X-Api-Key"); len(got) != 1 || got[0] != "server-key" {
			t.Errorf("X-API-Key = %q, want one managed value", got)
		}
	}

	if got := fixture.accepted.Load(); got != 1 {
		select {
		case err := <-fixture.serveErrors:
			t.Logf("first Serve error: %v", err)
		default:
		}

		t.Errorf("downstream connections = %d, want 1 keep-alive connection", got)
	}
}

func TestProxyH2MultiplexChecksEveryRequest(t *testing.T) {
	fixture := newProxyFixture(t, nil, nil)
	fixture.setManaged(map[string]string{"Authorization": "Bearer multiplexed"})
	client := fixture.client(t)

	const requests = 8

	start := make(chan struct{})

	var wg sync.WaitGroup
	for requestNumber := range requests {
		wg.Go(func() {
			<-start

			req, err := http.NewRequestWithContext(
				t.Context(),
				http.MethodGet,
				"https://credential.test/multiplex",
				nil,
			)
			if err != nil {
				t.Error(err)
				return
			}

			req.Header.Set("X-Request", string(rune('a'+requestNumber)))

			response, err := client.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			defer response.Body.Close()

			if response.StatusCode != http.StatusOK {
				t.Errorf("response status = %d, want %d", response.StatusCode, http.StatusOK)
			}

			if _, err := io.Copy(io.Discard, response.Body); err != nil {
				t.Error(err)
			}
		})
	}

	close(start)
	wg.Wait()

	seen := make(map[string]struct{}, requests)
	for range requests {
		record := fixture.nextRecord(t)

		seen[record.header.Get("X-Request")] = struct{}{}
		if got := record.header.Values("Authorization"); len(got) != 1 || got[0] != "Bearer multiplexed" {
			t.Errorf("Authorization = %q, want one managed value", got)
		}
	}

	if len(seen) != requests {
		t.Errorf("distinct per-request markers = %d, want %d", len(seen), requests)
	}

	if got := fixture.accepted.Load(); got != 1 {
		t.Errorf("downstream connections = %d, want 1 multiplexed connection", got)
	}
}

func TestProxyReturnsRedirectUnchanged(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://other.test/next")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	fixture := newProxyFixture(t, handler, nil)
	fixture.setManaged(map[string]string{"Authorization": "Bearer redirect"})
	client := fixture.client(t)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://credential.test/redirect", nil)
	if err != nil {
		t.Fatal(err)
	}

	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusTemporaryRedirect {
		t.Errorf("status = %d, want %d", response.StatusCode, http.StatusTemporaryRedirect)
	}

	if got := response.Header.Get("Location"); got != "https://other.test/next" {
		t.Errorf("Location = %q, want unchanged redirect", got)
	}

	if fixture.upstreamCount.Load() != 1 {
		t.Errorf("upstream requests = %d, want 1", fixture.upstreamCount.Load())
	}
}

func TestProxySourceFailureReturns403WithoutUpstreamRequest(t *testing.T) {
	fixture := newProxyFixture(t, nil, nil)
	fixture.setSourceError(errors.New("source unavailable with secret detail"))
	client := fixture.client(t)

	request, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		"https://credential.test/source-failure",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want %d", response.StatusCode, http.StatusForbidden)
	}

	if fixture.upstreamCount.Load() != 0 {
		t.Errorf("upstream requests = %d, want 0", fixture.upstreamCount.Load())
	}
}

func TestProxyRejectsUnsafeManagedHeaders(t *testing.T) {
	tests := []struct {
		name    string
		managed map[string]string
	}{
		{
			name:    "rendered value above header size limit",
			managed: map[string]string{"Authorization": strings.Repeat("a", maxRenderedValueBytes+1)},
		},
		{
			name: "case-insensitive duplicate names",
			managed: map[string]string{
				"Authorization": "Bearer one",
				"authorization": "Bearer two",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newProxyFixture(t, nil, nil)
			fixture.setManaged(tt.managed)
			client := fixture.client(t)

			request, err := http.NewRequestWithContext(
				t.Context(),
				http.MethodGet,
				"https://credential.test/managed",
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}

			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()

			if response.StatusCode != http.StatusForbidden {
				t.Errorf("status = %d, want %d", response.StatusCode, http.StatusForbidden)
			}

			if fixture.upstreamCount.Load() != 0 {
				t.Errorf("upstream requests = %d, want 0", fixture.upstreamCount.Load())
			}
		})
	}
}

func TestProxyRejectsUnsafeUpstreamTLS(t *testing.T) {
	tests := []struct {
		name   string
		config *tls.Config
	}{
		{
			name:   "implicit roots",
			config: &tls.Config{MinVersion: tls.VersionTLS12},
		},
		{
			name: "disabled verification",
			config: &tls.Config{
				MinVersion:         tls.VersionTLS12,
				RootCAs:            x509.NewCertPool(),
				InsecureSkipVerify: true,
			},
		},
		{
			name: "different server name",
			config: &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    x509.NewCertPool(),
				ServerName: "other.test",
			},
		},
		{
			name: "untrusted upstream certificate",
			config: &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    x509.NewCertPool(),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newProxyFixture(t, nil, func(opts *Options) {
				opts.UpstreamTLS = func(string) (*tls.Config, error) {
					return tt.config, nil
				}
			})
			client := fixture.client(t)

			request, err := http.NewRequestWithContext(
				t.Context(),
				http.MethodGet,
				"https://credential.test/upstream-tls",
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}

			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()

			if response.StatusCode != http.StatusBadGateway {
				t.Errorf("status = %d, want %d", response.StatusCode, http.StatusBadGateway)
			}

			if fixture.upstreamCount.Load() != 0 {
				t.Errorf("upstream requests = %d, want 0", fixture.upstreamCount.Load())
			}
		})
	}
}

func TestProxyGenerationRevocationCancelsInFlightRequest(t *testing.T) {
	upstreamStarted := make(chan struct{})
	upstreamCanceled := make(chan struct{})
	handler := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		close(upstreamStarted)
		<-req.Context().Done()
		close(upstreamCanceled)
	})
	fixture := newProxyFixture(t, handler, nil)
	fixture.setManaged(map[string]string{"Authorization": "Bearer revoked"})

	cancelReady := make(chan context.CancelFunc, 1)

	fixture.setBegin(func(ctx context.Context, _ Flow) (context.Context, func(), error) {
		forwardCtx, cancel := context.WithCancel(ctx)
		cancelReady <- cancel

		return forwardCtx, cancel, nil
	})
	client := fixture.client(t)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://credential.test/block", nil)
	if err != nil {
		t.Fatal(err)
	}

	result := make(chan int, 1)

	go func() {
		response, err := client.Do(request)
		if err != nil {
			result <- 0
			return
		}
		defer response.Body.Close()

		result <- response.StatusCode
	}()

	waitClosed(t, upstreamStarted, "upstream request did not start")

	var cancel context.CancelFunc
	select {
	case cancel = <-cancelReady:
	case <-time.After(spikeTimeout):
		t.Fatal("forward cancellation was not registered")
	}

	cancel()
	waitClosed(t, upstreamCanceled, "upstream request was not canceled")

	select {
	case status := <-result:
		if status != 0 && status != http.StatusBadGateway {
			t.Errorf("status = %d, want transport error or %d", status, http.StatusBadGateway)
		}
	case <-time.After(spikeTimeout):
		t.Fatal("downstream request did not finish after revocation")
	}
}

func TestProxyLeafCacheKeyIncludesVMGenerationAndName(t *testing.T) {
	ca := newTestCA(t)
	calls := make(map[leafKey]int)

	var mu sync.Mutex

	proxy, err := New(
		validTestOptions(ca, func(_ context.Context, name string, generation uint64) (tls.Certificate, error) {
			key := leafKey{name: name, generation: generation}

			mu.Lock()
			calls[key]++
			mu.Unlock()

			return ca.leaf(t, name), nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = proxy.Close()
	})

	flows := []Flow{
		{HostID: "vm-one", SNI: "one.test", CAGeneration: 1},
		{HostID: "vm-one", SNI: "one.test", CAGeneration: 1},
		{HostID: "vm-two", SNI: "one.test", CAGeneration: 1},
		{HostID: "vm-one", SNI: "one.test", CAGeneration: 2},
		{HostID: "vm-one", SNI: "two.test", CAGeneration: 1},
	}
	for _, flow := range flows {
		if _, err := proxy.leaf(t.Context(), flow); err != nil {
			t.Fatal(err)
		}
	}

	mu.Lock()
	defer mu.Unlock()

	if len(calls) != 3 {
		t.Fatalf("underlying leaf keys without host ID = %d, want 3 name/generation pairs", len(calls))
	}

	if got := calls[leafKey{name: "one.test", generation: 1}]; got != 2 {
		t.Errorf("one.test generation 1 calls = %d, want 2 for separate VM identities", got)
	}
}

func TestOptionsEnforceF13Limits(t *testing.T) {
	ca := newTestCA(t)

	defaults, err := New(validTestOptions(ca, ca.leafFunc(t)))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = defaults.Close()
	})

	if defaults.opts.HandshakeTimeout != 5*time.Second ||
		defaults.opts.HeaderTimeout != 5*time.Second ||
		defaults.opts.MaxHeaderBytes != 64<<10 ||
		defaults.opts.MaxConnections != 128 ||
		defaults.opts.MaxStreams != 32 {
		t.Fatalf("defaults = %+v, want interception resource limits", defaults.opts)
	}

	tests := []struct {
		name   string
		change func(*Options)
	}{
		{name: "handshake", change: func(opts *Options) { opts.HandshakeTimeout = 5*time.Second + 1 }},
		{name: "header timeout", change: func(opts *Options) { opts.HeaderTimeout = 5*time.Second + 1 }},
		{name: "header bytes", change: func(opts *Options) { opts.MaxHeaderBytes = 64<<10 + 1 }},
		{name: "connections", change: func(opts *Options) { opts.MaxConnections = 129 }},
		{name: "streams", change: func(opts *Options) { opts.MaxStreams = 33 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validTestOptions(ca, ca.leafFunc(t))
			tt.change(&opts)

			if _, err := New(opts); err == nil {
				t.Fatal("New() succeeded above interception resource limit")
			}
		})
	}
}

func TestProxyEnforcesConnectionLimit(t *testing.T) {
	fixture := newProxyFixture(t, nil, func(opts *Options) {
		opts.MaxConnections = 1
	})

	first := fixture.dialTLS(t, "http/1.1")
	if err := first.SetDeadline(time.Now().Add(spikeTimeout)); err != nil {
		t.Fatal(err)
	}

	raw, err := (&net.Dialer{Timeout: spikeTimeout}).DialContext(t.Context(), "tcp", fixture.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = raw.Close()
	})

	second := tls.Client(raw, &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    fixture.downstreamRoots,
		ServerName: fixture.flow.SNI,
		NextProtos: []string{"http/1.1"},
	})
	if err := second.HandshakeContext(t.Context()); err == nil {
		t.Fatal("second TLS handshake succeeded above the connection limit")
	}
}

func TestProxyConnectionLimitIsPerHostIdentity(t *testing.T) {
	ca := newTestCA(t)
	opts := validTestOptions(ca, ca.leafFunc(t))
	opts.MaxConnections = 1

	proxy, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = proxy.Close()
	})

	add := func(hostID string) (net.Conn, net.Conn, error) {
		server, client := net.Pipe()
		_, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)

		return server, client, proxy.addConn(server, cancel, hostID)
	}

	firstServer, firstClient, err := add("vm-one")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = firstServer.Close()
		_ = firstClient.Close()
	})

	secondServer, secondClient, err := add("vm-two")
	if err != nil {
		t.Fatalf("different host identity was denied: %v", err)
	}

	t.Cleanup(func() {
		_ = secondServer.Close()
		_ = secondClient.Close()
	})

	thirdServer, thirdClient, err := add("vm-one")
	if !errors.Is(err, errConnectionLimit) {
		t.Fatalf("same-host connection error = %v, want %v", err, errConnectionLimit)
	}

	_ = thirdServer.Close()
	_ = thirdClient.Close()

	proxy.removeConn(firstServer)
	proxy.removeConn(secondServer)
}

func TestProxyEnforcesHandshakeTimeout(t *testing.T) {
	fixture := newProxyFixture(t, nil, func(opts *Options) {
		opts.HandshakeTimeout = 100 * time.Millisecond
	})

	conn, err := (&net.Dialer{Timeout: spikeTimeout}).DialContext(t.Context(), "tcp", fixture.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = conn.Close()
	})

	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	buffer := make([]byte, 1)
	if _, err := conn.Read(buffer); err == nil {
		t.Fatal("non-TLS connection remained open after handshake timeout")
	} else {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatal("proxy did not enforce its handshake timeout")
		}
	}
}

func TestProxyEnforcesH1HeaderTimeout(t *testing.T) {
	fixture := newProxyFixture(t, nil, func(opts *Options) {
		opts.HeaderTimeout = 100 * time.Millisecond
	})

	conn := fixture.dialTLS(t, "http/1.1")
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\n"); err != nil {
		t.Fatal(err)
	}

	if _, err := io.Copy(io.Discard, conn); err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatal("proxy did not enforce its request-header timeout")
		}
	}

	if fixture.upstreamCount.Load() != 0 {
		t.Errorf("upstream requests = %d, want 0", fixture.upstreamCount.Load())
	}
}

func TestProxyEnforcesH2PrefaceTimeout(t *testing.T) {
	fixture := newProxyFixture(t, nil, func(opts *Options) {
		opts.HeaderTimeout = 100 * time.Millisecond
	})

	conn := fixture.dialTLS(t, "h2")
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	if _, err := io.WriteString(conn, http2.ClientPreface[:4]); err != nil {
		t.Fatal(err)
	}

	if _, err := io.Copy(io.Discard, conn); err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatal("proxy did not enforce its HTTP/2 preface timeout")
		}
	}

	if fixture.upstreamCount.Load() != 0 {
		t.Errorf("upstream requests = %d, want 0", fixture.upstreamCount.Load())
	}
}

func newProxyFixture(t *testing.T, handler http.Handler, mutate func(*Options)) *proxyFixture {
	t.Helper()

	upstreamCA := newTestCA(t)
	upstreamCert := upstreamCA.leaf(t, "credential.test")
	fixture := &proxyFixture{
		flow: Flow{
			HostID:           "vm-test",
			SNI:              "credential.test",
			Destination:      testDestination,
			PolicyGeneration: 11,
			RuleGeneration:   12,
			CAGeneration:     13,
		},
		records:     make(chan recordedRequest, 128),
		serveErrors: make(chan error, 128),
		events:      make(chan Event, 128),
		managed:     map[string]string{"Authorization": "Bearer default"},
	}

	if handler == nil {
		handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		})
	}

	fixture.upstream = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fixture.upstreamCount.Add(1)

		fixture.records <- recordedRequest{
			path:   req.URL.RequestURI(),
			proto:  req.Proto,
			header: req.Header.Clone(),
		}

		handler.ServeHTTP(w, req)
	}))
	fixture.upstream.EnableHTTP2 = true
	fixture.upstream.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{upstreamCert},
	}
	fixture.upstream.StartTLS()

	upstreamAddr, err := netip.ParseAddrPort(fixture.upstream.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	downstreamCA := newTestCA(t)
	fixture.downstreamRoots = downstreamCA.pool
	downstreamCert := downstreamCA.leaf(t, fixture.flow.SNI)

	opts := Options{
		Leaf: func(context.Context, string, uint64) (tls.Certificate, error) {
			return downstreamCert, nil
		},
		Resolve: func(context.Context, string, uint64) (map[string]string, error) {
			fixture.mu.Lock()
			defer fixture.mu.Unlock()

			return maps.Clone(fixture.managed), fixture.sourceErr
		},
		Dial: func(ctx context.Context, destination netip.AddrPort) (net.Conn, error) {
			if destination != fixture.flow.Destination {
				return nil, errors.New("dial destination changed")
			}

			return (&net.Dialer{}).DialContext(ctx, "tcp", upstreamAddr.String())
		},
		UpstreamTLS: func(name string) (*tls.Config, error) {
			if name != fixture.flow.SNI {
				return nil, errors.New("upstream name changed")
			}

			return &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    upstreamCA.pool,
			}, nil
		},
		BeginForward: func(ctx context.Context, flow Flow) (context.Context, func(), error) {
			fixture.mu.Lock()
			begin := fixture.begin
			fixture.mu.Unlock()

			if begin != nil {
				return begin(ctx, flow)
			}

			forwardCtx, cancel := context.WithCancel(ctx)

			return forwardCtx, cancel, nil
		},
		OnEvent: func(event Event) {
			fixture.events <- event
		},
	}
	if mutate != nil {
		mutate(&opts)
	}

	fixture.proxy, err = New(opts)
	if err != nil {
		t.Fatal(err)
	}

	fixture.listener, err = (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	var serves sync.WaitGroup

	acceptDone := make(chan struct{})
	testContext := t.Context()

	go func() {
		defer close(acceptDone)

		for {
			conn, err := fixture.listener.Accept()
			if err != nil {
				return
			}

			fixture.accepted.Add(1)
			serves.Go(func() {
				if err := fixture.proxy.Serve(testContext, conn, fixture.flow); err != nil {
					fixture.serveErrors <- err
				}
			})
		}
	}()

	t.Cleanup(func() {
		_ = fixture.listener.Close()
		_ = fixture.proxy.Close()

		serves.Wait()
		<-acceptDone
		fixture.upstream.Close()
	})

	return fixture
}

func (f *proxyFixture) client(t *testing.T) *http.Client {
	t.Helper()

	config := &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    f.downstreamRoots,
		ServerName: f.flow.SNI,
		NextProtos: []string{"h2"},
	}
	transport := &http.Transport{
		Proxy:               nil,
		ForceAttemptHTTP2:   true,
		MaxConnsPerHost:     1,
		MaxIdleConnsPerHost: 1,
		TLSClientConfig:     config,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", f.listener.Addr().String())
		},
	}
	t.Cleanup(transport.CloseIdleConnections)

	return &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (f *proxyFixture) dialTLS(t *testing.T, protocol string) *tls.Conn {
	t.Helper()

	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: spikeTimeout},
		Config: &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    f.downstreamRoots,
			ServerName: f.flow.SNI,
			NextProtos: []string{protocol},
		},
	}

	raw, err := dialer.DialContext(t.Context(), "tcp", f.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	conn, ok := raw.(*tls.Conn)
	if !ok {
		_ = raw.Close()

		t.Fatal("TLS dialer returned a non-TLS connection")
	}

	t.Cleanup(func() {
		_ = conn.Close()
	})

	return conn
}

func (f *proxyFixture) setManaged(managed map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.managed = maps.Clone(managed)
	f.sourceErr = nil
}

func (f *proxyFixture) setSourceError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.sourceErr = err
}

func (f *proxyFixture) setBegin(begin func(context.Context, Flow) (context.Context, func(), error)) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.begin = begin
}

func (f *proxyFixture) nextRecord(t *testing.T) recordedRequest {
	t.Helper()

	select {
	case record := <-f.records:
		return record
	case <-time.After(spikeTimeout):
		t.Fatal("upstream request was not recorded")
		return recordedRequest{}
	}
}

func newTestCA(t *testing.T) *testCertificateAuthority {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          randomSerial(t),
		Subject:               pkix.Name{CommonName: "sbxr test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(cert)

	return &testCertificateAuthority{cert: cert, key: key, pool: pool}
}

func (ca *testCertificateAuthority) leaf(t *testing.T, name string) tls.Certificate {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: randomSerial(t),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}

	return tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: key}
}

func (ca *testCertificateAuthority) leafFunc(
	t *testing.T,
) func(context.Context, string, uint64) (tls.Certificate, error) {
	t.Helper()

	return func(_ context.Context, name string, _ uint64) (tls.Certificate, error) {
		return ca.leaf(t, name), nil
	}
}

func randomSerial(t *testing.T) *big.Int {
	t.Helper()

	limit := new(big.Int).Lsh(big.NewInt(1), 128)

	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		t.Fatal(err)
	}

	return serial
}

func validTestOptions(
	ca *testCertificateAuthority,
	leaf func(context.Context, string, uint64) (tls.Certificate, error),
) Options {
	return Options{
		Leaf: leaf,
		Resolve: func(context.Context, string, uint64) (map[string]string, error) {
			return map[string]string{"Authorization": "Bearer test"}, nil
		},
		Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
			return nil, errors.New("unused")
		},
		UpstreamTLS: func(string) (*tls.Config, error) {
			return &tls.Config{RootCAs: ca.pool}, nil
		},
		BeginForward: func(ctx context.Context, _ Flow) (context.Context, func(), error) {
			forwardCtx, cancel := context.WithCancel(ctx)
			return forwardCtx, cancel, nil
		},
	}
}

func waitClosed(t *testing.T, ch <-chan struct{}, message string) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(spikeTimeout):
		t.Fatal(message)
	}
}

func drainEvents(events <-chan Event) []Event {
	var drained []Event

	for {
		select {
		case event := <-events:
			drained = append(drained, event)
		default:
			return drained
		}
	}
}
