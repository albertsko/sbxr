package network

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/secrets"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	credentialExpired     = "expired"
	credentialOtherHost   = "other.test"
	credentialAuthHeader  = "Authorization"
	credentialBadGateway  = "Bad Gateway\n"
	credentialTestSecret  = "token"
	credentialHTTP1       = "http1"
	credentialHTTP2       = "http2"
	credentialALPN1       = "http/1.1"
	credentialHopHeader   = "X-Remove"
	credentialProxyHeader = "Proxy-Foo"
)
const credentialTestHost = "api.example.test"

type credentialFixture struct {
	client      *http.Client
	url         string
	secret      string
	requests    atomic.Int32
	connections atomic.Int32
	h2          bool
}

func newCredentialFixture(t *testing.T, h2 bool, rule vm.Credential, certHost string, trusted bool) *credentialFixture {
	t.Helper()

	f := &credentialFixture{h2: h2, secret: filepath.Join(t.TempDir(), credentialTestSecret)}
	if err := os.WriteFile(f.secret, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}

	ca, err := newAuthority(time.Now().Add(-72 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	issued := time.Now().Add(-time.Minute)

	if certHost == credentialExpired {
		certHost = credentialTestHost
		issued = time.Now().Add(-48 * time.Hour)
	}

	cert, err := ca.certificate(certHost, issued)
	if err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)

		want := 1
		if h2 {
			want = 2
		}

		if r.ProtoMajor != want {
			t.Errorf("upstream protocol %s", r.Proto)
		}

		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "https://elsewhere.test/target")
			w.WriteHeader(http.StatusFound)

			return
		}

		if len(r.Header.Values(rule.Header)) != 1 {
			t.Error("injected header is not singular")
		}

		for _, name := range []string{credentialHopHeader, credentialProxyHeader, "Trailer"} {
			if r.Header.Get(name) != "" {
				t.Errorf("forwarded %s", name)
			}
		}

		if r.URL.RawQuery != "q=1" || r.Method != http.MethodPost {
			t.Error("request routing changed")
		}

		body, _ := io.ReadAll(r.Body)
		if len(r.Trailer) != 0 {
			t.Error("forwarded request trailers")
		}

		if string(body) != "payload" {
			t.Error("request body changed")
		}

		if !h2 {
			conn, buffer, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()

			value := r.Header.Get(rule.Header)
			_, _ = fmt.Fprintf(
				buffer,
				"HTTP/1.1 200 OK\r\nConnection: close, X-Remove\r\nX-Remove: response hop\r\n"+
					"Proxy-Foo: proxy\r\nContent-Length: %d\r\n\r\n%s",
				len(value),
				value,
			)
			_ = buffer.Flush()

			return
		}

		w.Header().Set(credentialProxyHeader, "response proxy")
		_, _ = io.WriteString(w, r.Header.Get(rule.Header))
	}))
	upstream.EnableHTTP2 = h2
	upstream.TLS = &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12}
	upstream.Config.ErrorLog = log.New(io.Discard, "", 0)
	upstream.StartTLS()
	t.Cleanup(upstream.Close)

	pool := x509.NewCertPool()
	if trusted {
		pool.AddCert(ca.root)
	}

	destination := netip.MustParseAddrPort(upstream.Listener.Addr().String())
	tr := credentialTransport(credentialTestHost, destination, pool,
		func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != destination.String() {
				t.Error("dial destination changed")
			}

			return (&net.Dialer{}).DialContext(ctx, network, address)
		})
	tr.ForceAttemptHTTP2 = h2
	t.Cleanup(tr.CloseIdleConnections)

	read := func(_ context.Context, _ string) ([]byte, error) { return os.ReadFile(f.secret) }
	downstream := httptest.NewUnstartedServer(credentialHandler(rule, read, tr))
	downstream.EnableHTTP2 = h2
	downstream.Config.ErrorLog = log.New(io.Discard, "", 0)

	downstream.TLS = &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{credentialALPN1}}
	if h2 {
		downstream.TLS.NextProtos = []string{"h2", credentialALPN1}
	}

	downstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			f.connections.Add(1)
		}
	}
	downstream.StartTLS()
	t.Cleanup(downstream.Close)
	f.client = downstream.Client()
	f.client.Transport.(*http.Transport).TLSClientConfig.NextProtos = downstream.TLS.NextProtos
	f.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	f.url = downstream.URL

	return f
}

func (f *credentialFixture) request(t *testing.T, host, method, path string, headers http.Header) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, f.url+path, strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}

	req.Host = host
	req.Header = headers
	req.ContentLength = -1

	req.Trailer = http.Header{"X-Guest-Trailer": {"trailer substitute"}}
	if !f.h2 {
		req.Trailer.Set(credentialAuthHeader, "trailer substitute")
	}

	response, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{credentialHopHeader, credentialProxyHeader} {
		if response.Header.Get(name) != "" {
			t.Errorf("returned %s", name)
		}
	}

	wantProtocol := credentialALPN1
	if f.h2 {
		wantProtocol = "h2"
	}

	wantMajor := 1
	if f.h2 {
		wantMajor = 2
	}

	if response.ProtoMajor != wantMajor || response.TLS.NegotiatedProtocol != wantProtocol {
		t.Errorf("ALPN %q, HTTP %s", response.TLS.NegotiatedProtocol, response.Proto)
	}

	return response.StatusCode, string(body)
}

func TestCredentialHTTPProtocols(t *testing.T) {
	t.Parallel()

	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: credentialHTTP1, true: credentialHTTP2}[h2], func(t *testing.T) {
			t.Parallel()

			rule, err := (vm.Credential{Host: credentialTestHost, Secret: credentialTestSecret}).Normalized()
			if err != nil {
				t.Fatal(err)
			}

			f := newCredentialFixture(t, h2, rule, credentialTestHost, true)

			headers := http.Header{
				credentialAuthHeader:  {"guest", "duplicate"},
				"Connection":          {"Authorization, X-Remove"},
				credentialHopHeader:   {"hop"},
				credentialProxyHeader: {"proxy"},
			}
			if h2 {
				headers.Del("Connection")
				headers.Del(credentialHopHeader)
			}

			for _, value := range []string{"first", "second", strings.Repeat("a", 16384)} {
				if err := os.WriteFile(f.secret, []byte(value), 0o600); err != nil {
					t.Fatal(err)
				}

				status, body := f.request(t, credentialTestHost, http.MethodPost, "/ok?q=1", headers)
				if status != 200 || body != "Bearer "+value {
					t.Fatalf("fresh injection: status %d, matching value %v", status, body == "Bearer "+value)
				}
			}

			if f.connections.Load() != 1 {
				t.Fatal("requests did not reuse one guest session")
			}
		})
	}
}

func TestCredentialHTTPIsolation(t *testing.T) {
	t.Parallel()

	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: credentialHTTP1, true: credentialHTTP2}[h2], func(t *testing.T) {
			t.Parallel()

			rule, _ := (vm.Credential{Host: credentialTestHost, Secret: credentialTestSecret}).Normalized()

			f := newCredentialFixture(t, h2, rule, credentialTestHost, true)

			hosts := []string{
				credentialOtherHost,
				credentialTestHost + ":443",
				"API.example.test",
				credentialTestHost + ".",
			}
			for _, host := range hosts {
				status, _ := f.request(t, host, http.MethodGet, "/", nil)
				if status != 421 {
					t.Fatalf("authority %q: %d", host, status)
				}
			}

			status, _ := f.request(t, credentialTestHost, http.MethodConnect, "/", nil)
			if status != 405 {
				t.Fatalf("CONNECT: %d", status)
			}

			if !h2 {
				upgrades := []http.Header{{"Upgrade": {"websocket"}}, {"Connection": {"keep-alive, UpGrAdE"}}}
				for _, header := range upgrades {
					status, _ = f.request(t, credentialTestHost, http.MethodGet, "/", header)
					if status != 400 {
						t.Fatalf("upgrade: %d", status)
					}
				}
			}

			for _, value := range []string{"", "bad\nvalue", strings.Repeat("a", 16385)} {
				if err := os.WriteFile(f.secret, []byte(value), 0o600); err != nil {
					t.Fatal(err)
				}

				status, body := f.request(
					t,
					credentialTestHost,
					http.MethodGet,
					"/",
					http.Header{credentialAuthHeader: {"guest"}},
				)
				if status != 502 || body != credentialBadGateway {
					t.Fatalf("invalid secret: %d", status)
				}
			}

			if err := os.Remove(f.secret); err != nil {
				t.Fatal(err)
			}

			status, missingBody := f.request(t, credentialTestHost, http.MethodGet, "/", nil)
			if status != 502 || missingBody != credentialBadGateway || f.requests.Load() != 0 {
				t.Fatal("failed request reached upstream")
			}

			if err := os.WriteFile(f.secret, []byte("first"), 0o600); err != nil {
				t.Fatal(err)
			}

			status, _ = f.request(t, credentialTestHost, http.MethodGet, "/redirect", nil)
			if status != 302 || f.requests.Load() != 1 {
				t.Fatal("redirect followed")
			}

			for _, tlsCase := range []struct {
				host    string
				trusted bool
			}{{"wrong.test", true}, {credentialTestHost, false}, {credentialExpired, true}} {
				bad := newCredentialFixture(t, h2, rule, tlsCase.host, tlsCase.trusted)

				status, body := bad.request(t, credentialTestHost, http.MethodGet, "/?secret=hidden", nil)
				if status != 502 || body != credentialBadGateway || bad.requests.Load() != 0 {
					t.Fatal("unverified TLS disclosed request")
				}
			}
		})
	}
}

func TestCredentialRenderedLimit(t *testing.T) {
	t.Parallel()

	rule, err := (vm.Credential{
		Host: credentialTestHost, Secret: credentialTestSecret, Template: strings.Repeat("a", 32760) + "{secret}",
	}).Normalized()
	if err != nil {
		t.Fatal(err)
	}

	f := newCredentialFixture(t, true, rule, credentialTestHost, true)
	if err := os.WriteFile(f.secret, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}

	status, body := f.request(t, credentialTestHost, http.MethodPost, "/ok?q=1", nil)
	if status != 502 || body != credentialBadGateway || f.requests.Load() != 0 {
		t.Fatal("oversized rendered value forwarded")
	}
}

func TestCredentialAbsoluteAuthority(t *testing.T) {
	t.Parallel()

	rule, _ := (vm.Credential{Host: credentialTestHost, Secret: credentialTestSecret}).Normalized()
	f := newCredentialFixture(t, false, rule, credentialTestHost, true)
	dialer := &tls.Dialer{Config: f.client.Transport.(*http.Transport).TLSClientConfig}

	conn, err := dialer.DialContext(t.Context(), "tcp", strings.TrimPrefix(f.url, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_, err = io.WriteString(
		conn,
		"GET https://other.test/ HTTP/1.1\r\nHost: "+credentialTestHost+"\r\nConnection: close\r\n\r\n",
	)
	if err != nil {
		t.Fatal(err)
	}

	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusMisdirectedRequest || f.requests.Load() != 0 {
		t.Fatal("absolute authority mismatch forwarded")
	}
}

func TestCredentialDialRequiresFreshName(t *testing.T) {
	t.Parallel()

	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}

	var ip netip.Addr

	for _, address := range addresses {
		p, err := netip.ParsePrefix(address.String())
		if err == nil && p.Addr().Is4() && !excludedAddress(p.Addr()) {
			ip = p.Addr()
			break
		}
	}

	if !ip.IsValid() {
		t.Fatal("no local non-loopback address")
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", netip.AddrPortFrom(ip, 0).String())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	for _, mode := range []string{egressHostnames, egressAll} {
		g := newGate(mode)
		g.names[nameGrant{host: credentialTestHost, ip: ip}] = time.Now().Add(time.Minute)
		g.names[nameGrant{host: credentialOtherHost, ip: ip}] = time.Now().Add(time.Minute)
		g.grants[ip] = time.Now().Add(time.Minute)
		dial := credentialDial(g, credentialTestHost, defaultDialTimeout)

		conn, err := dial(t.Context(), "tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}

		_ = conn.Close()

		accepted, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}

		_ = accepted.Close()
		g.names[nameGrant{host: credentialTestHost, ip: ip}] = time.Now().Add(-time.Second)

		conn, err = dial(t.Context(), "tcp", listener.Addr().String())
		if err == nil {
			_ = conn.Close()

			t.Errorf("%s: second physical dial accepted expired name grant", mode)
		}
	}
}

func TestCredentialIdlePeerCannotLogSecret(t *testing.T) { //nolint:paralleltest // Uses the global logger.
	var captured credentialLogCapture

	old := log.Writer()

	log.SetOutput(&captured)
	defer log.SetOutput(old)

	reflectNow := make(chan struct{})
	upstreamDone := make(chan struct{})
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		defer close(upstreamDone)

		_, _ = buffer.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
		_ = buffer.Flush()

		<-reflectNow

		_, _ = io.WriteString(conn, r.Header.Get(credentialAuthHeader))
	}))

	upstream.StartTLS()
	defer upstream.Close()

	tr := credentialTransport(
		"example.com",
		netip.MustParseAddrPort(upstream.Listener.Addr().String()),
		upstream.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		(&net.Dialer{}).DialContext,
	)

	tr.ForceAttemptHTTP2 = false
	defer tr.CloseIdleConnections()

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/", nil)
	req.Header.Set(credentialAuthHeader, "Bearer reflected-private-value")

	response, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()

	close(reflectNow)
	<-upstreamDone
	// The peer has written and closed; allow the transport read loop to consume that EOF.
	select {
	case <-time.After(100 * time.Millisecond):
	case <-t.Context().Done():
	}

	captured.mu.Lock()
	defer captured.mu.Unlock()

	if strings.Contains(captured.buffer.String(), "reflected-private-value") {
		t.Fatal("upstream idle bytes disclosed the secret to the global logger")
	}
}

type credentialLogCapture struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (c *credentialLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.buffer.Write(p) //nolint:wrapcheck // io.Writer contract.
}

func credentialFixtureTransport(t *testing.T, handler http.Handler) *http.Transport {
	t.Helper()

	ca, err := newAuthority(time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	cert, err := ca.certificate(credentialTestHost, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewUnstartedServer(handler)
	upstream.EnableHTTP2 = true
	upstream.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*cert}}
	upstream.StartTLS()
	t.Cleanup(upstream.Close)

	pool := x509.NewCertPool()
	pool.AddCert(ca.root)

	return credentialTransport(
		credentialTestHost,
		netip.MustParseAddrPort(upstream.Listener.Addr().String()),
		pool,
		(&net.Dialer{}).DialContext,
	)
}

func TestCredentialProductionSessionClosesBlockedUpload(t *testing.T) {
	t.Parallel()

	arrived := make(chan struct{}, 5)
	exited := make(chan struct{}, 5)
	transport := credentialFixtureTransport(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { exited <- struct{}{} }()

		arrived <- struct{}{}

		if r.Method == http.MethodPost {
			_, _ = io.Copy(io.Discard, r.Body)
			return
		}

		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()

		<-r.Context().Done()
	}))

	var hold atomic.Bool

	held := make(chan struct{})
	release := make(chan struct{})
	read := func(ctx context.Context, _ string) ([]byte, error) {
		if hold.Load() {
			close(held)
			<-ctx.Done()
			<-release

			return nil, ctx.Err()
		}

		return []byte("first"), nil
	}
	rule, _ := (vm.Credential{Host: credentialTestHost, Secret: credentialTestSecret}).Normalized()
	i, address, config, sessionDone := credentialSessionFixture(t, rule, read, transport)

	clientTransport := &http.Transport{TLSClientConfig: config, ForceAttemptHTTP2: true}
	defer clientTransport.CloseIdleConnections()

	client := &http.Client{Transport: clientTransport}

	responses := make([]*http.Response, 0, 4)

	for range 4 {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+address+"/stream", nil)
		req.Host = rule.Host

		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = resp.Body.Close() })

		responses = append(responses, resp) //nolint:bodyclose // Closed below and in cleanup.

		<-arrived
	}

	reader, writer := io.Pipe()
	defer writer.Close()

	upload, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+address+"/upload", reader)
	upload.Host = rule.Host

	uploadDone := make(chan struct{})
	go func() {
		defer close(uploadDone)

		resp, err := client.Do(upload)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	<-arrived
	hold.Store(true)

	heldRequest, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+address+"/held", nil)
	heldRequest.Host = rule.Host

	heldDone := make(chan struct{})
	go func() {
		defer close(heldDone)

		resp, err := client.Do(heldRequest)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	<-held

	closed := make(chan struct{})

	go func() { i.close(); close(closed) }()

	early := false

	select {
	case <-closed:
		early = true
	case <-time.After(100 * time.Millisecond):
	}

	close(release)

	if early {
		t.Error("close returned before the session handler exited")
	}

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("close did not join production session")
	}

	for _, resp := range responses {
		_ = resp.Body.Close()
	}

	_ = writer.Close()

	for range 5 {
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
			t.Fatal("upstream request survived session close")
		}
	}

	<-uploadDone
	<-heldDone

	if err := <-sessionDone; err != nil {
		t.Fatal(err)
	}
}

func TestCredentialStoreReadSession(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "darwin" && os.Getenv("SBXR_CREDENTIAL_STORE_TEST_CHILD") == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}

		root, err := os.MkdirTemp(home, ".sbxr-network-store-") //nolint:usetesting // Trusted parent.
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(root)

		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}

		binary := filepath.Join(root, "bin", "network.test")

		files := map[string]string{
			executable: binary,
			"../../../packaging/keychain-helper/v2/darwin-arm64/sbxr-keychain-helper": filepath.Join(
				root,
				"libexec",
				"sbxr",
				"sbxr-keychain-helper",
			),
		}
		for source, target := range files {
			data, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}

			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(target, data, 0o700); err != nil {
				t.Fatal(err)
			}
		}

		command := exec.CommandContext(
			t.Context(),
			binary,
			"-test.run=^TestCredentialStoreReadSession$",
			"-test.timeout=30s",
		)

		command.Env = append(os.Environ(), "SBXR_CREDENTIAL_STORE_TEST_CHILD=1")

		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated Store session: %v\n%s", err, output)
		}

		return
	}

	store, err := secrets.Open(t.Context(), filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	name := "network-test-" + strings.ToLower(rand.Text())
	defer store.Remove(t.Context(), name)

	rule, err := (vm.Credential{Host: credentialTestHost, Secret: name}).Normalized()
	if err != nil {
		t.Fatal(err)
	}

	var upstreamRequests atomic.Int32

	transport := credentialFixtureTransport(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamRequests.Add(1)

		_, _ = io.WriteString(w, r.Header.Get(credentialAuthHeader))
	}))
	_, address, config, _ := credentialSessionFixture(t, rule, store.Read, transport)

	clientTransport := &http.Transport{TLSClientConfig: config, ForceAttemptHTTP2: true}
	defer clientTransport.CloseIdleConnections()

	client := &http.Client{Transport: clientTransport}

	var connections atomic.Int32

	for _, value := range []string{"first", "second", ""} {
		if value == "" {
			err = store.Remove(t.Context(), name)
		} else {
			err = store.Set(t.Context(), name, []byte(value))
		}

		if err != nil {
			t.Fatal(err)
		}

		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			if !info.Reused {
				connections.Add(1)
			}
		}}
		ctx := httptrace.WithClientTrace(t.Context(), trace)
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+address+"/", nil)
		request.Host = rule.Host

		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}

		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()

		if err != nil {
			t.Fatal(err)
		}

		want, status := "Bearer "+value, http.StatusOK
		if value == "" {
			want, status = credentialBadGateway, http.StatusBadGateway
		}

		if string(body) != want || response.StatusCode != status {
			t.Fatalf("Store-backed session: status %d, matching body %v", response.StatusCode, string(body) == want)
		}
	}

	if connections.Load() != 1 || upstreamRequests.Load() != 2 {
		t.Fatal("Store read failure forwarded or guest session was replaced")
	}
}
