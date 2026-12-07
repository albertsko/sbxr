package network

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	trustroots "github.com/albertsko/sbxr/internal/host/roots"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
)

const (
	runtimeParser    = "parser"
	runtimeHandshake = "handshake"
	runtimeRevoked   = "revoked"
)

func TestRuntimeSelectiveCredentials(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{egressAll, egressHostnames} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			for _, h2 := range []bool{false, true} {
				t.Run(map[bool]string{false: credentialHTTP1, true: credentialHTTP2}[h2], func(t *testing.T) {
					t.Parallel()
					f := newRuntimeCredentialFixture(t, mode, false)
					client := f.client(t, h2)
					req, _ := http.NewRequestWithContext(
						t.Context(),
						http.MethodGet,
						"https://"+credentialTestHost+"/",
						nil,
					)

					resp, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}

					body, err := io.ReadAll(resp.Body)
					_ = resp.Body.Close()

					if err != nil {
						t.Fatal(err)
					}

					if string(body) != "Bearer boot-token" {
						t.Fatalf(
							"eligible header mismatch: got_bytes=%d want_bytes=%d",
							len(body),
							len("Bearer boot-token"),
						)
					}

					if resp.ProtoMajor != map[bool]int{false: 1, true: 2}[h2] {
						t.Fatalf("protocol = %s", resp.Proto)
					}

					if f.reads.Load() != 1 || f.dials.Load() != 1 {
						t.Fatalf("secret reads/dials = %d/%d, want 1/1", f.reads.Load(), f.dials.Load())
					}
				})
			}
		})
	}
}

type runtimeCredentialFixture struct {
	runtime     *Runtime
	guest       *fixture
	gate        *gate
	interceptor *interceptor
	pool        *x509.CertPool
	arrived     chan struct{}
	reads       atomic.Int32
	dials       atomic.Int32
	requests    atomic.Int32
}

func newRuntimeCredentialFixture(t *testing.T, mode string, withoutRules bool) *runtimeCredentialFixture {
	t.Helper()

	ca, err := newAuthority(time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	cert, err := ca.certificate(credentialTestHost, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	f := &runtimeCredentialFixture{arrived: make(chan struct{}, 1)}
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)

		if r.URL.Path == "/blocked" {
			f.arrived <- struct{}{}

			<-r.Context().Done()

			return
		}

		_, _ = io.WriteString(w, r.Header.Get("Authorization"))
	}))
	upstream.Config.ErrorLog = log.New(io.Discard, "", 0)
	upstream.EnableHTTP2 = true
	upstream.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*cert}}
	upstream.StartTLS()
	t.Cleanup(upstream.Close)

	options := CredentialOptions{
		Rules: []vm.Credential{
			{Host: credentialTestHost, Secret: credentialTestSecret},
			{Host: credentialOtherHost, Secret: credentialTestSecret},
		},
		ReadSecret: func(context.Context, string) ([]byte, error) { f.reads.Add(1); return []byte("boot-token"), nil },
	}

	if withoutRules {
		options.Rules = nil
	}

	r, err := New(t.Context(), vm.Egress{Mode: mode}, vm.DNS{Mode: routeCloudflare}, options)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(r.Close)
	g := r.dns.gate
	ip := netip.MustParseAddr("192.0.2.10")

	g.mu.Lock()
	g.names[nameGrant{host: credentialTestHost, ip: ip}] = time.Now().Add(time.Minute)
	g.grants[ip] = time.Now().Add(time.Minute)
	g.mu.Unlock()
	g.dialPhysical = func(ctx context.Context, network, _ string) (net.Conn, error) {
		f.dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.root)

	if r.interceptor != nil {
		r.interceptor.roots = pool.Clone()
	}

	link, err := newEndpoint(r.Guest)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(link.Close)
	link.SetLinkAddress(GuestMAC)
	guest := newGuestStack(t, link)
	t.Cleanup(guest.Close)

	f.runtime = r
	f.guest = &fixture{guest: guest, host: r.stack, guestLink: link, hostLink: r.link, guestFile: r.Guest}

	f.gate, f.interceptor, f.pool = g, r.interceptor, pool
	if r.interceptor == nil {
		return f
	}

	block, _ := pem.Decode(r.CAPEM())

	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}

	f.pool.AddCert(root)

	return f
}

func (f *runtimeCredentialFixture) client(t *testing.T, h2 bool) *http.Client {
	t.Helper()

	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: f.pool, ServerName: credentialTestHost},
		ForceAttemptHTTP2: h2,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return gonet.DialContextTCP(
				ctx,
				f.guest.guest,
				tcpip.FullAddress{Addr: addressFromNetip(netip.MustParseAddr("192.0.2.10")), Port: 443},
				ipv4.ProtocolNumber,
			)
		},
	}
	t.Cleanup(tr.CloseIdleConnections)

	return &http.Client{Transport: tr, Timeout: 3 * time.Second}
}

func TestRuntimeCredentialAuthority(t *testing.T) {
	t.Parallel()

	options := CredentialOptions{
		Rules: []vm.Credential{
			{Host: credentialTestHost, Secret: credentialTestSecret},
			{Host: credentialOtherHost, Secret: credentialTestSecret},
		},
		ReadSecret: func(context.Context, string) ([]byte, error) { t.Error("boot read a secret"); return nil, io.EOF },
	}

	first, err := New(t.Context(), vm.Egress{Mode: egressAll}, vm.DNS{Mode: routeCloudflare}, options)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	ca := first.CAPEM()
	if len(ca) == 0 {
		t.Fatal("credential runtime has no public CA")
	}

	second, err := New(t.Context(), vm.Egress{Mode: egressAll}, vm.DNS{Mode: routeCloudflare}, options)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	if bytes.Equal(ca, second.CAPEM()) {
		t.Fatal("two boots reused a CA")
	}

	ca[0] = '!'
	if bytes.Equal(ca, first.CAPEM()) {
		t.Fatal("CA returned shared storage")
	}

	plain, err := New(t.Context(), vm.Egress{Mode: egressAll}, vm.DNS{Mode: routeCloudflare}, CredentialOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()

	if plain.CAPEM() != nil || plain.interceptor != nil {
		t.Fatal("no-rule runtime created an authority")
	}

	options.Rules[0].Host = "INVALID host"
	if invalid, err := New(
		t.Context(),
		vm.Egress{Mode: egressAll},
		vm.DNS{Mode: routeCloudflare},
		options,
	); err == nil {
		invalid.Close()
		t.Fatal("invalid rules accepted")
	}
}

func TestRuntimeCredentialClose(t *testing.T) {
	t.Parallel()

	for _, stage := range []string{runtimeParser, runtimeHandshake, credentialHTTP1, credentialHTTP2} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			f := newRuntimeCredentialFixture(t, egressAll, false)

			conn, err := gonet.DialContextTCP(
				t.Context(),
				f.guest.guest,
				tcpip.FullAddress{Addr: addressFromNetip(netip.MustParseAddr("192.0.2.10")), Port: 443},
				ipv4.ProtocolNumber,
			)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			switch stage {
			case runtimeParser:
				_, _ = conn.Write([]byte{22, 3})
			case runtimeHandshake:
				_, _ = conn.Write(runtimeClientHello(t))

				_ = conn.SetReadDeadline(time.Now().Add(testTimeout))
				if _, err := io.ReadFull(conn, make([]byte, 5)); err != nil {
					t.Fatalf("server did not start TLS handshake: %v", err)
				}

				_ = conn.SetReadDeadline(time.Time{})
			default:
				_ = conn.Close()
				client := f.client(t, stage == credentialHTTP2)

				done := make(chan struct{})
				go func() {
					defer close(done)

					req, _ := http.NewRequestWithContext(
						t.Context(),
						http.MethodGet,
						"https://"+credentialTestHost+"/blocked",
						nil,
					)

					resp, err := client.Do(req)
					if err == nil {
						_ = resp.Body.Close()
					}
				}()

				select {
				case <-f.arrived:
				case <-time.After(testTimeout):
					t.Fatal("upstream request not started")
				}

				defer func() { <-done }()
			}

			waitFor(t, func() bool { return f.runtime.stack.Stats().TCPFlows > 0 })

			done := make(chan struct{})

			go func() { f.runtime.Close(); close(done) }()

			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("Runtime.Close did not join blocked " + stage)
			}

			if stage == runtimeParser || stage == runtimeHandshake {
				if f.dials.Load() != 0 || f.reads.Load() != 0 {
					t.Fatal("inspection opened an unused upstream or read a secret")
				}
			}
		})
	}
}

func TestRuntimeCredentialRawReplay(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{
		"other-name", "cname", "dns-refresh", "ech", "non443", "no-rules",
		credentialExpired, "invalid-record", "oversize-record",
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := newRuntimeCredentialFixture(t, egressAll, kind == "no-rules")
			port := uint16(443)
			extensions := helloSNI(credentialTestHost)

			switch kind {
			case "other-name":
				extensions = helloSNI(credentialOtherHost)
			case "cname":
				f.gate.remember(grantAnswer(t, credentialTestHost+".", dns.TypeA,
					credentialTestHost+". 60 IN CNAME "+credentialOtherHost+".",
					credentialOtherHost+". 60 IN A 192.0.2.10"), time.Now())
				extensions = helloSNI(credentialOtherHost)
			case "dns-refresh":
				f.runtime.dns.invalidateDiscovery()
			case "ech":
				extensions = append(extensions, helloExtension(0xfe0d, []byte{0})...)
			case "non443":
				port = 8443
			case credentialExpired:
				f.gate.mu.Lock()
				f.gate.names[nameGrant{host: credentialTestHost, ip: netip.MustParseAddr("192.0.2.10")}] = time.Now().
					Add(-time.Second)
				f.gate.mu.Unlock()
			}

			original := helloRecord(helloHandshake(extensions))
			if kind == "invalid-record" {
				original = []byte("not TLS at all")
			}

			if kind == "oversize-record" {
				original = []byte{22, 3, 3, 0xff, 0xff}
			}

			original = append(original, []byte("trailing bytes")...)

			listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			f.gate.dialPhysical = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
			}

			type receipt struct {
				data []byte
				err  error
			}

			received := make(chan receipt, 1)

			tcpListener := listener.(*net.TCPListener)
			if err := tcpListener.SetDeadline(time.Now().Add(testTimeout)); err != nil {
				t.Fatal(err)
			}

			finished := make(chan struct{})
			go func() {
				defer close(finished)

				conn, err := listener.Accept()
				if err != nil {
					received <- receipt{err: err}
					return
				}
				defer conn.Close()

				_ = conn.SetDeadline(time.Now().Add(testTimeout))
				data := make([]byte, len(original))

				_, err = io.ReadFull(conn, data)
				received <- receipt{data: data, err: err}

				if err != nil {
					return
				}

				_, _ = io.WriteString(conn, "raw response")
				_ = conn.(*net.TCPConn).CloseWrite()
				_, _ = io.Copy(io.Discard, conn)
			}()

			conn, err := gonet.DialContextTCP(
				t.Context(),
				f.guest.guest,
				tcpip.FullAddress{Addr: addressFromNetip(netip.MustParseAddr("192.0.2.10")), Port: port},
				ipv4.ProtocolNumber,
			)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			for _, b := range original {
				if _, err = conn.Write([]byte{b}); err != nil {
					t.Fatal(err)
				}
			}

			reply, err := io.ReadAll(conn)
			_ = conn.CloseWrite()

			if err != nil || string(reply) != "raw response" {
				t.Errorf("raw half-close response = %q, %v", reply, err)
			}

			got := <-received
			if got.err != nil {
				t.Errorf("receive raw stream: %v", got.err)
			} else if !bytes.Equal(got.data, original) {
				t.Error("raw stream did not preserve original bytes")
			}

			if f.reads.Load() != 0 {
				t.Error("raw connection read a secret")
			}

			<-finished
		})
	}
}

func TestRuntimeCredentialGateAndUpstream(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{noneMode, runtimeRevoked, "untrusted"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			mode := egressHostnames
			if kind == noneMode {
				mode = noneMode
			}

			f := newRuntimeCredentialFixture(t, mode, false)
			if kind == runtimeRevoked {
				f.interceptor.readSecret = func(context.Context, string) ([]byte, error) {
					f.gate.mu.Lock()
					clear(f.gate.names)
					f.gate.mu.Unlock()

					return []byte("boot-token"), nil
				}
			}

			if kind == "untrusted" {
				f.interceptor.roots = x509.NewCertPool()
			}

			client := f.client(t, false)
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+credentialTestHost+"/", nil)

			resp, err := client.Do(req)
			if kind == noneMode {
				if err == nil {
					_ = resp.Body.Close()

					t.Fatal("none mode allowed HTTPS")
				}

				if f.reads.Load() != 0 || f.dials.Load() != 0 {
					t.Fatal("none mode read secret or opened physical socket")
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			defer resp.Body.Close()

			if resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("status=%d, want 502", resp.StatusCode)
			}

			if kind == runtimeRevoked && f.dials.Load() != 0 {
				t.Fatal("revoked name grant reached physical dial")
			}
		})
	}
}

func TestRuntimeCredentialInspectionCancellation(t *testing.T) {
	t.Parallel()
	f := newRuntimeCredentialFixture(t, egressAll, false)

	conn, err := gonet.DialContextTCP(
		t.Context(),
		f.guest.guest,
		tcpip.FullAddress{Addr: addressFromNetip(netip.MustParseAddr("192.0.2.10")), Port: 443},
		ipv4.ProtocolNumber,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_, _ = conn.Write([]byte{22, 3})

	waitFor(t, func() bool { return f.runtime.stack.Stats().TCPFlows == 1 })
	f.runtime.stack.cancel()

	done := make(chan struct{})
	go func() { defer close(done); _, _ = conn.Read(make([]byte, 1)) }()

	select {
	case <-done:
	case <-time.After(time.Second):
		_ = conn.Close()

		<-done
		t.Fatal("cancellation left ClientHello inspection blocked")
	}

	if f.dials.Load() != 0 {
		t.Fatal("cancelled inspection opened a physical socket")
	}
}

func runtimeClientHello(t *testing.T) []byte {
	t.Helper()

	server, client := net.Pipe()

	done := make(chan struct{})
	go func() {
		defer close(done)

		conn := tls.Client(client, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: credentialTestHost})
		_ = conn.HandshakeContext(t.Context())
	}()

	wire, _, err := captureClientHello(server)
	_ = server.Close()
	_ = client.Close()

	<-done

	if err != nil {
		t.Fatal(err)
	}

	return wire
}

func TestRuntimeCredentialTrustRoots(t *testing.T) {
	t.Parallel()

	fallback, err := trustroots.Pool()
	if err != nil {
		t.Fatal(err)
	}

	for _, kind := range []string{"nil-pool", "empty-pool", "failed-load"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			var (
				pool    *x509.CertPool
				loadErr error
			)

			if kind == "empty-pool" {
				pool = x509.NewCertPool()
			}

			if kind == "failed-load" {
				loadErr = io.ErrUnexpectedEOF
			}

			got, err := credentialTrustRoots(pool, loadErr)
			if err != nil || got == nil || !got.Equal(fallback) {
				t.Fatal("unavailable system roots did not use Mozilla fallback")
			}
		})
	}

	authority, err := newAuthority(time.Now())
	if err != nil {
		t.Fatal(err)
	}

	custom := x509.NewCertPool()
	custom.AddCert(authority.root)

	got, err := credentialTrustRoots(custom, nil)
	if err != nil || !got.Equal(custom) {
		t.Fatal("usable system roots were replaced")
	}
}

func TestRuntimeCredentialDialTimeout(t *testing.T) {
	t.Parallel()
	f := newRuntimeCredentialFixture(t, egressAll, false)
	f.runtime.stack.dialTimeout = 50 * time.Millisecond
	dialElapsed := make(chan time.Duration, 1)
	f.gate.dialPhysical = func(ctx context.Context, _, _ string) (net.Conn, error) {
		started := time.Now()

		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			dialElapsed <- time.Since(started)
			return nil, ctx.Err()
		case <-timer.C:
			return nil, context.DeadlineExceeded
		}
	}
	client := f.client(t, false)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+credentialTestHost+"/", nil)
	started := time.Now()

	response, err := client.Do(req)
	elapsed := time.Since(started)

	if err != nil {
		t.Fatal(err)
	}

	defer response.Body.Close()

	if response.StatusCode != http.StatusBadGateway {
		t.Fatalf("status=%d, want 502", response.StatusCode)
	}

	select {
	case duration := <-dialElapsed:
		if duration < 40*time.Millisecond || duration > time.Second {
			t.Fatalf("physical dial timeout elapsed=%s", duration)
		}
	default:
		t.Fatal("physical dial did not observe context expiry")
	}

	if elapsed > time.Second {
		t.Fatalf("upstream connect ignored stack timeout: %s", elapsed)
	}
}

func TestRuntimeCredentialDeniedBeforeHello(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"excluded", noneMode, "ungranted"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			mode := egressHostnames
			if kind == noneMode {
				mode = noneMode
			}

			f := newRuntimeCredentialFixture(t, mode, false)

			ip := netip.MustParseAddr("192.0.2.10")
			if kind == "excluded" {
				ip = netip.MustParseAddr("127.0.0.1")
			}

			if kind == "ungranted" {
				f.gate.mu.Lock()
				clear(f.gate.grants)
				f.gate.mu.Unlock()
			}

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			done := make(chan error, 1)

			go func() {
				conn, err := gonet.DialContextTCP(
					ctx,
					f.guest.guest,
					tcpip.FullAddress{Addr: addressFromNetip(ip), Port: 443},
					ipv4.ProtocolNumber,
				)
				if err != nil {
					done <- err
					return
				}
				defer conn.Close()

				_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))

				_, err = conn.Read(make([]byte, 1))
				done <- err
			}()

			select {
			case err := <-done:
				if err == nil {
					t.Fatal("denied connection accepted application bytes")
				}
			case <-time.After(time.Second):
				t.Fatal("denied connection waited for ClientHello")
			}

			if f.reads.Load() != 0 || f.dials.Load() != 0 {
				t.Fatal("denied connection accessed secret or physical socket")
			}
		})
	}
}
