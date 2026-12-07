package network

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func TestCredentialSelection(t *testing.T) {
	t.Parallel()

	rule := vm.Credential{Host: credentialTestHost, Secret: credentialTestSecret}
	ip := netip.MustParseAddr("192.0.2.1")

	for _, tc := range []struct {
		name, sni string
		port      uint16
		granted   bool
		want      bool
	}{
		{"exact", credentialTestHost, 443, true, true},
		{"different", credentialOtherHost, 443, true, false},
		{"uppercase", "API.example.test", 443, true, false},
		{"port", credentialTestHost, 8443, true, false},
		{"no-grant", credentialTestHost, 443, false, false},
		{credentialExpired, credentialTestHost, 443, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newGate(egressAll)
			if tc.granted {
				g.names[nameGrant{host: credentialTestHost, ip: ip}] = time.Now().Add(time.Minute)
			}

			if tc.name == credentialExpired {
				g.names[nameGrant{host: credentialTestHost, ip: ip}] = time.Now().Add(-time.Second)
			}

			interceptor, err := newInterceptor(
				[]vm.Credential{rule, {Host: credentialOtherHost, Secret: credentialTestSecret}},
				g,
				nil,
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}
			defer interceptor.close()

			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()

			done := make(chan struct{})
			go func() {
				defer close(done)

				c := tls.Client(client, &tls.Config{ServerName: tc.sni, MinVersion: tls.VersionTLS12})
				_ = c.HandshakeContext(t.Context())
			}()

			conn, selected, err := interceptor.selectTLS(server, netip.AddrPortFrom(ip, tc.port))
			if err != nil || (selected != nil) != tc.want {
				t.Errorf("selection = %v, %v, want %v", selected, err, tc.want)
			}

			_ = conn.Close()

			<-done

			if len(interceptor.authority.leaves) != 0 {
				t.Error("selection minted a certificate")
			}
		})
	}
}

func TestCredentialSessionProtocolsAndClose(t *testing.T) {
	t.Parallel()

	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: credentialHTTP1, true: credentialHTTP2}[h2], func(t *testing.T) {
			t.Parallel()

			rule, _ := (vm.Credential{Host: credentialTestHost, Secret: credentialTestSecret}).Normalized()

			var block atomic.Bool

			started := make(chan struct{}, 4)
			read := func(ctx context.Context, _ string) ([]byte, error) {
				if block.Load() {
					started <- struct{}{}

					<-ctx.Done()
				}

				return nil, io.EOF
			}

			interceptor, err := newInterceptor([]vm.Credential{rule}, newGate(egressAll), read, nil)
			if err != nil {
				t.Fatal(err)
			}

			t.Cleanup(interceptor.close)

			listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			serving := make(chan error, 1)

			go func() {
				conn, err := listener.Accept()
				if err != nil {
					serving <- err
					return
				}

				serving <- interceptor.serveHTTP(
					t.Context(), conn, netip.MustParseAddrPort("192.0.2.1:443"), rule, defaultDialTimeout,
				)
			}()

			pool := x509.NewCertPool()
			pool.AddCert(interceptor.authority.root)

			protocols := []string{credentialALPN1}
			if h2 {
				protocols = []string{"h2", credentialALPN1}
			}

			transport := &http.Transport{
				TLSClientConfig: &tls.Config{
					RootCAs:    pool,
					ServerName: credentialTestHost,
					NextProtos: protocols,
					MinVersion: tls.VersionTLS12,
				},
				ForceAttemptHTTP2: h2,
			}
			defer transport.CloseIdleConnections()

			client := &http.Client{Transport: transport}
			req, _ := http.NewRequestWithContext(
				t.Context(),
				http.MethodGet,
				"https://"+listener.Addr().String()+"/",
				nil,
			)
			req.Host = credentialTestHost

			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}

			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()

			want := 1
			if h2 {
				want = 2
			}

			if response.ProtoMajor != want || response.TLS.NegotiatedProtocol != protocols[0] ||
				response.StatusCode != http.StatusBadGateway {
				t.Fatalf("protocol/status = %s/%d", response.Proto, response.StatusCode)
			}

			interceptor.close()

			select {
			case err := <-serving:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("session did not join")
			}
		})
	}
}

func TestCredentialActiveStreamsAndGate(t *testing.T) {
	t.Parallel()

	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}

	var ip netip.Addr

	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address.String())
		if err == nil && prefix.Addr().Is4() && !excludedAddress(prefix.Addr()) {
			ip = prefix.Addr()
			break
		}
	}

	if !ip.IsValid() {
		t.Fatal("no non-loopback local IPv4 address for gate integration")
	}

	destination := netip.AddrPortFrom(ip, 0)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", destination.String())
	if err != nil {
		t.Fatal(err)
	}

	destination = netip.MustParseAddrPort(listener.Addr().String())

	ca, err := newAuthority(time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	cert, err := ca.certificate(credentialTestHost, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	continueStreams := make(chan struct{})
	arrived := make(chan struct{}, 16)
	released := make(chan struct{}, 16)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer first" {
			t.Error("missing injected value")
		}

		arrived <- struct{}{}

		if r.URL.Path == "/body" {
			_, _ = io.Copy(io.Discard, r.Body)
		} else {
			w.WriteHeader(http.StatusOK)
			_ = http.NewResponseController(w).Flush()

			select {
			case <-continueStreams:
				_, _ = io.WriteString(w, "still-live")
				_ = http.NewResponseController(w).Flush()

				<-r.Context().Done()
			case <-r.Context().Done():
			}
		}

		released <- struct{}{}
	}))
	_ = upstream.Listener.Close()
	upstream.Listener = listener
	upstream.EnableHTTP2 = true
	upstream.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*cert}}

	upstream.StartTLS()
	defer upstream.Close()

	pool := x509.NewCertPool()
	pool.AddCert(ca.root)

	rule, _ := (vm.Credential{Host: credentialTestHost, Secret: credentialTestSecret}).Normalized()
	g := newGate(egressHostnames)
	g.names[nameGrant{host: rule.Host, ip: ip}] = time.Now().Add(time.Minute)
	g.grants[ip] = time.Now().Add(time.Minute)

	transport := credentialTransport(rule.Host, destination, pool, g.DialContext)
	defer transport.CloseIdleConnections()

	downstream := httptest.NewUnstartedServer(
		credentialHandler(
			rule,
			func(context.Context, string) ([]byte, error) { return []byte("first"), nil },
			transport,
		),
	)
	downstream.EnableHTTP2 = true

	downstream.StartTLS()
	defer downstream.Close()

	client, url := downstream.Client(), downstream.URL
	client.Timeout = 2 * time.Second
	// A canceled HTTP/2 stream must cancel upstream without terminating its sibling streams.
	for range 4 {
		ctx, cancel := context.WithCancel(t.Context())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url+"/stream", nil)
		req.Host = rule.Host

		resp, err := client.Do(req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}

		<-arrived

		if resp.ProtoMajor != 2 {
			t.Error("stream did not negotiate HTTP/2")
		}

		cancel()

		_ = resp.Body.Close()

		select {
		case <-released:
		case <-time.After(2 * time.Second):
			t.Fatal("stream cancellation did not reach upstream")
		}
	}
	// Cancellation also interrupts a request body that has not finished arriving.
	bodyReader, bodyWriter := io.Pipe()
	bodyCtx, bodyCancel := context.WithCancel(t.Context())
	bodyReq, _ := http.NewRequestWithContext(bodyCtx, http.MethodPost, url+"/body", bodyReader)
	bodyReq.Host = rule.Host

	bodyDone := make(chan struct{})
	go func() {
		defer close(bodyDone)

		resp, err := client.Do(bodyReq)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	<-arrived
	bodyCancel()

	_ = bodyWriter.Close()

	select {
	case <-bodyDone:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked body request did not cancel")
	}

	select {
	case <-released:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked upstream body did not cancel")
	}

	responses := make([]*http.Response, 0, 4)

	for range 4 {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, url+"/stream", nil)
		req.Host = rule.Host

		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			t.Fatalf("established connection revoked: %d", resp.StatusCode)
		}

		responses = append(responses, resp) //nolint:bodyclose // All concurrent response bodies are closed below.

		<-arrived
	}

	g.mu.Lock()
	g.grants[ip] = time.Now().Add(-time.Second)
	g.names[nameGrant{host: rule.Host, ip: ip}] = time.Now().Add(-time.Second)
	g.mu.Unlock()
	close(continueStreams)

	for _, resp := range responses {
		data := make([]byte, len("still-live"))
		if _, err := io.ReadFull(resp.Body, data); err != nil || string(data) != "still-live" {
			t.Fatal("established stream was revoked", err)
		}

		_ = resp.Body.Close()

		<-released
	}
	// A new physical dial rechecks the expired grant.
	tr := credentialTransport(rule.Host, destination, pool, g.DialContext)
	defer tr.CloseIdleConnections()

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+rule.Host+"/", nil)

	resp, err := tr.RoundTrip(req)
	if err == nil {
		_ = resp.Body.Close()

		t.Fatal("new dial bypassed expired gate")
	}

	if g.allows(netip.MustParseAddr("127.0.0.1"), time.Now()) {
		t.Fatal("loopback exclusion changed")
	}
}

func TestCredentialSessionReadTimeout(t *testing.T) {
	t.Parallel()

	for _, handshake := range []bool{false, true} {
		t.Run(map[bool]string{false: "hello", true: "headers"}[handshake], func(t *testing.T) {
			t.Parallel()

			rule, _ := (vm.Credential{Host: credentialTestHost, Secret: credentialTestSecret}).Normalized()

			i, err := newInterceptor([]vm.Credential{rule}, newGate(egressAll), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer i.close()

			server, client := net.Pipe()
			defer client.Close()

			done := make(chan error, 1)
			go func() {
				done <- i.serveHTTP(
					t.Context(), server, netip.MustParseAddrPort("192.0.2.1:443"), rule, defaultDialTimeout,
				)
			}()

			conn := client

			if handshake {
				pool := x509.NewCertPool()
				pool.AddCert(i.authority.root)

				conn = tls.Client(
					client,
					&tls.Config{RootCAs: pool, ServerName: rule.Host, MinVersion: tls.VersionTLS12},
				)
				if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\n"); err != nil {
					t.Fatal(err)
				}
			}

			started := time.Now()
			_ = conn.SetReadDeadline(time.Now().Add(7 * time.Second))
			_, _ = io.Copy(io.Discard, conn)

			if time.Since(started) < 4*time.Second {
				t.Fatal("connection closed before read timeout")
			}

			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("read timeout did not end session")
			}
		})
	}
}

func TestCredentialRuleSnapshot(t *testing.T) {
	t.Parallel()

	rule := vm.Credential{Host: credentialTestHost, Secret: credentialTestSecret}

	invalid := [][]vm.Credential{
		{
			rule,
			rule,
		},
		{{Host: "UPPER.test", Secret: credentialTestSecret}},
		{{Host: credentialTestHost, Secret: "bad name"}},
	}
	for _, rules := range invalid {
		if i, err := newInterceptor(rules, newGate(egressAll), nil, x509.NewCertPool()); err == nil {
			i.close()
			t.Fatal("invalid rules accepted")
		}
	}

	rules := []vm.Credential{rule}

	i, err := newInterceptor(rules, newGate(egressAll), nil, x509.NewCertPool())
	if err != nil {
		t.Fatal(err)
	}
	defer i.close()

	rules[0].Host = "changed.test"
	rules[0].Secret = "changed"

	server, client := net.Pipe()
	defer client.Close()

	done := make(chan error, 1)

	normalized, _ := rule.Normalized()
	go func() {
		done <- i.serveHTTP(
			t.Context(), server, netip.MustParseAddrPort("192.0.2.1:443"), normalized, defaultDialTimeout,
		)
	}()

	pool := x509.NewCertPool()
	pool.AddCert(i.authority.root)

	conn := tls.Client(client, &tls.Config{RootCAs: pool, ServerName: rule.Host, MinVersion: tls.VersionTLS12})
	if err := conn.HandshakeContext(t.Context()); err != nil {
		t.Fatal("caller mutation changed rules", err)
	}

	_ = client.Close()

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func credentialTestSession(
	t *testing.T,
	read func(context.Context, string) ([]byte, error),
) (*interceptor, string, *tls.Config, <-chan error) {
	t.Helper()

	rule, _ := (vm.Credential{Host: credentialTestHost, Secret: credentialTestSecret}).Normalized()

	return credentialSessionFixture(t, rule, read, nil)
}

func credentialSessionFixture(
	t *testing.T,
	rule vm.Credential,
	read func(context.Context, string) ([]byte, error),
	transport *http.Transport,
) (*interceptor, string, *tls.Config, <-chan error) {
	t.Helper()

	i, err := newInterceptor([]vm.Credential{rule}, newGate(egressAll), read, nil)
	if err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { i.close(); _ = listener.Close() })

	done := make(chan error, 1)

	go func() {
		c, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}

		destination := netip.MustParseAddrPort("192.0.2.1:443")
		if transport == nil {
			done <- i.serveHTTP(t.Context(), c, destination, rule, defaultDialTimeout)
			return
		}

		done <- i.serveSession(t.Context(), c, destination, rule, transport)
	}()

	pool := x509.NewCertPool()
	pool.AddCert(i.authority.root)

	return i, listener.Addr().
			String(),
		&tls.Config{
			RootCAs:    pool,
			ServerName: rule.Host,
			MinVersion: tls.VersionTLS12,
		}, done
}

func TestCredentialOptionsAndConnect(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		method, host string
		want         int
	}{
		{http.MethodOptions, credentialTestHost, 502},
		{http.MethodOptions, credentialOtherHost, 421},
		{http.MethodConnect, credentialOtherHost, 405},
	} {
		t.Run(tc.method+tc.host, func(t *testing.T) {
			t.Parallel()
			_, address, config, _ := credentialTestSession(
				t,
				func(context.Context, string) ([]byte, error) { return nil, io.EOF },
			)

			conn, err := (&tls.Dialer{Config: config}).DialContext(t.Context(), "tcp", address)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			_, err = io.WriteString(conn, tc.method+" * HTTP/1.1\r\nHost: "+tc.host+"\r\n\r\n")
			if err != nil {
				t.Fatal(err)
			}

			response, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()

			if response.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", response.StatusCode, tc.want)
			}
		})
	}
}

func TestCredentialUpstreamHasNoResponseTimeout(t *testing.T) {
	t.Parallel()

	tr := credentialTransport(
		credentialTestHost,
		netip.MustParseAddrPort("192.0.2.1:443"),
		nil,
		(&net.Dialer{}).DialContext,
	)
	if tr.ResponseHeaderTimeout != 0 {
		t.Fatal("upstream response headers have an unsolicited timeout")
	}
}

func credentialH2Peer(t *testing.T, address string, config *tls.Config) (net.Conn, *http2.Framer) {
	t.Helper()

	config.NextProtos = []string{"h2"}

	conn, err := (&tls.Dialer{Config: config}).DialContext(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	if conn.(*tls.Conn).ConnectionState().NegotiatedProtocol != "h2" {
		t.Fatal("HTTP/2 not negotiated")
	}

	_, err = io.WriteString(conn, http2.ClientPreface)
	if err != nil {
		t.Fatal(err)
	}

	fr := http2.NewFramer(conn, conn)
	if err := fr.WriteSettings(); err != nil {
		t.Fatal(err)
	}

	fr.ReadMetaHeaders = hpack.NewDecoder(4096, nil)

	return conn, fr
}

func TestCredentialHTTP2HeaderDeadline(t *testing.T) {
	t.Parallel()

	var reads atomic.Int32

	_, address, config, _ := credentialTestSession(
		t,
		func(context.Context, string) ([]byte, error) { reads.Add(1); return nil, io.EOF },
	)

	conn, fr := credentialH2Peer(t, address, config)
	if err := fr.WriteHeaders(
		http2.HeadersFrameParam{StreamID: 1, BlockFragment: []byte{0x82}, EndHeaders: false},
	); err != nil {
		t.Fatal(err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(7 * time.Second))
	started := time.Now()

	for {
		_, err := fr.ReadFrame()
		if err != nil {
			break
		}
	}

	if time.Since(started) > 6*time.Second {
		t.Fatal("stalled HTTP/2 headers exceeded five-second bound")
	}

	if reads.Load() != 0 {
		t.Fatal("incomplete headers read a secret")
	}
}

func TestCredentialExactHeaderLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		h2    bool
		limit int
	}{{false, 65536}, {false, 65537}, {true, 65536}, {true, 65537}} {
		h2, limit := tc.h2, tc.limit
		name := map[bool]string{false: credentialHTTP1, true: credentialHTTP2}[h2] + strconv.Itoa(limit)
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			wantStatus, wantReads := 502, int32(1)
			if limit > 65536 {
				wantStatus, wantReads = 431, 0
			}

			var reads atomic.Int32

			_, address, config, _ := credentialTestSession(
				t,
				func(context.Context, string) ([]byte, error) { reads.Add(1); return nil, io.EOF },
			)
			if !h2 {
				conn, err := (&tls.Dialer{Config: config}).DialContext(t.Context(), "tcp", address)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()

				prefix := "GET / HTTP/1.1\r\nHost: " + credentialTestHost + "\r\nX-Large: "

				_, err = io.WriteString(conn, prefix+strings.Repeat("a", limit-len(prefix)-4)+"\r\n\r\n")
				if err != nil {
					t.Fatal(err)
				}

				response, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()

				if response.StatusCode != wantStatus {
					t.Fatalf("oversized HTTP/1 header status %d", response.StatusCode)
				}
			} else {
				conn, fr := credentialH2Peer(t, address, config)

				var block bytes.Buffer

				encoder := hpack.NewEncoder(&block)
				fields := []hpack.HeaderField{
					{Name: ":method", Value: "GET"},
					{Name: ":scheme", Value: "https"},
					{Name: ":authority", Value: credentialTestHost},
					{Name: ":path", Value: "/"},
				}

				size := uint32(0)
				for _, f := range fields {
					size += f.Size()
					if err := encoder.WriteField(f); err != nil {
						t.Fatal(err)
					}
				}

				large := hpack.HeaderField{
					Name:  "x-large",
					Value: strings.Repeat("a", limit-int(size)-32-len("x-large")),
				}
				if err := encoder.WriteField(large); err != nil {
					t.Fatal(err)
				}

				data := block.Bytes()

				first := min(len(data), 16000)
				if err := fr.WriteHeaders(
					http2.HeadersFrameParam{
						StreamID:      1,
						BlockFragment: data[:first],
						EndStream:     true,
						EndHeaders:    first == len(data),
					},
				); err != nil {
					t.Fatal(err)
				}

				for data = data[first:]; len(data) > 0; {
					n := min(len(data), 16000)
					if err := fr.WriteContinuation(1, n == len(data), data[:n]); err != nil {
						t.Fatal(err)
					}

					data = data[n:]
				}

				_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))

				for {
					frame, err := fr.ReadFrame()
					if err != nil {
						t.Fatal(err)
					}

					if headers, ok := frame.(*http2.MetaHeadersFrame); ok {
						for _, field := range headers.Fields {
							if field.Name == ":status" && field.Value != strconv.Itoa(wantStatus) {
								t.Fatalf("oversized HTTP/2 header status %s", field.Value)
							}
						}

						break
					}
				}
			}

			if reads.Load() != wantReads {
				t.Fatal("oversized headers reached credential handler")
			}
		})
	}
}
