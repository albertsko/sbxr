package httpsproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPS(t *testing.T) {
	t.Parallel()

	const host = "example.com"

	addr := netip.MustParseAddrPort("127.0.0.1:443")

	var (
		calls, requests, connections atomic.Int32
		granted, approved            atomic.Bool
	)
	granted.Store(true)
	approved.Store(true)

	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)

		want := strconv.Itoa(int(n))
		if !approved.Load() {
			want = "guest"
		}

		if r.Host != host || r.Header.Get("Authorization") != want {
			t.Error("unexpected host or credential")
		}

		w.WriteHeader(http.StatusNoContent)
	}))
	defer origin.Close()

	p, err := New(func(h string, ip netip.Addr) bool {
		return granted.Load() && h == host && ip == addr.Addr()
	}, func(h string) bool {
		return approved.Load() && h == host
	}, func(context.Context, string) (string, string, error) {
		n := calls.Add(1)
		if n > 2 {
			return "", "", errors.New("provider unavailable")
		}

		return "Authorization", strconv.Itoa(int(n)), nil
	})
	if err != nil {
		t.Fatal(err)
	}

	other, err := New(p.granted, p.approved, p.header)
	if err != nil || bytes.Equal(p.CA(), other.CA()) {
		t.Fatal("expected independent boot CAs")
	}

	p.roots = x509.NewCertPool()
	p.roots.AddCert(origin.Certificate())
	p.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != addr.String() {
			return nil, errors.New("unexpected upstream address")
		}

		return new(net.Dialer).DialContext(ctx, network, origin.Listener.Addr().String())
	}

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(p.CA()) || !roots.AppendCertsFromPEM(other.CA()) {
		t.Fatal("missing public boot CA")
	}

	ctx := t.Context()

	transport := &http.Transport{DialTLSContext: func(_ context.Context, _, _ string) (net.Conn, error) {
		connections.Add(1)

		client, server := net.Pipe()
		go p.HTTPS(ctx, server, addr)

		return tls.Client(client, &tls.Config{ServerName: host, RootCAs: roots, MinVersion: tls.VersionTLS12}), nil
	}}
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	check := func(authority string, status int) {
		t.Helper()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.com/", nil)
		if err != nil {
			t.Fatal(err)
		}

		req.Host = authority
		req.Header.Set("Authorization", "guest")

		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()

		if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != status {
			t.Fatalf("got %d, want %d, read error %v", resp.StatusCode, status, err)
		}
	}

	check(host, http.StatusNoContent)
	check("other.example", http.StatusForbidden)
	check(host+":8443", http.StatusForbidden)
	check(host+":443", http.StatusNoContent)
	granted.Store(false)
	check(host, http.StatusForbidden)
	granted.Store(true)
	check(host, http.StatusBadGateway)

	if connections.Load() != 1 || calls.Load() != 3 || requests.Load() != 2 {
		t.Fatal("expected per-request checks on one connection")
	}

	transport.CloseIdleConnections()

	other.dial = p.dial
	other.roots = x509.NewCertPool()
	p = other

	check(host, http.StatusBadGateway)

	if calls.Load() != 3 || requests.Load() != 2 {
		t.Fatal("untrusted upstream reached the provider or received a request")
	}

	transport.CloseIdleConnections()
	approved.Store(false)

	roots = x509.NewCertPool()
	roots.AddCert(origin.Certificate())

	check(host, http.StatusNoContent)

	if calls.Load() != 3 || requests.Load() != 3 {
		t.Fatal("ordinary TLS did not pass through unchanged")
	}
}
