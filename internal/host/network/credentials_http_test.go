package network

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
			w.Header().Set("Connection", credentialHopHeader)
			w.Header().Set(credentialHopHeader, "response hop")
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

			status, _ = f.request(t, credentialTestHost, http.MethodGet, "/", nil)
			if status != 502 || f.requests.Load() != 0 {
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
