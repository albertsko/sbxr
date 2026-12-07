package network

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
)

func TestCredentialDebugRefusal(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_DEBUG_CHILD") == "1" {
		options := CredentialOptions{
			ReadSecret: func(context.Context, string) ([]byte, error) { return nil, io.EOF },
			Rules:      []vm.Credential{{Host: credentialTestHost, Secret: credentialTestSecret}},
		}

		runtime, err := New(t.Context(), vm.Egress{Mode: egressAll}, vm.DNS{Mode: routeCloudflare}, options)
		if runtime != nil {
			runtime.Close()
		}

		if err == nil || !strings.Contains(err.Error(), "GODEBUG") {
			t.Fatal("credential startup did not reject GODEBUG HTTP/2 logging")
		}

		return
	}

	for _, level := range []string{"1", "2", "10", "20"} {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCredentialDebugRefusal$")

		child.Env = append(os.Environ(), "SBXR_DEBUG_CHILD=1", "GODEBUG=http2debug="+level)
		if output, err := child.CombinedOutput(); err != nil {
			t.Errorf("level %s: %v\n%s", level, err, output)
		}
	}
}

func TestCredentialGuestConnectionReuse(t *testing.T) {
	t.Parallel()

	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: credentialHTTP1, true: credentialHTTP2}[h2], func(t *testing.T) {
			t.Parallel()
			f := newRuntimeCredentialFixture(t, egressHostnames, false)
			client := f.client(t, h2)

			for attempt := range 2 {
				reused := false
				trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }}
				ctx := httptrace.WithClientTrace(t.Context(), trace)
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+credentialTestHost+"/", nil)

				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}

				_, err = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()

				if err != nil {
					t.Fatal(err)
				}

				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status=%d", resp.StatusCode)
				}

				if reused != (h2 && attempt == 1) {
					t.Fatalf("attempt %d reused=%v", attempt, reused)
				}
			}
		})
	}
}

func TestCredentialSessionExpiredGrant(t *testing.T) {
	t.Parallel()
	f := newRuntimeCredentialFixture(t, egressHostnames, false)
	client := f.client(t, true)

	for attempt := range 2 {
		reused := false
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }}
		req, _ := http.NewRequestWithContext(
			httptrace.WithClientTrace(t.Context(), trace),
			http.MethodGet,
			"https://"+credentialTestHost+"/",
			nil,
		)

		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		_, err = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()

		if err != nil {
			t.Fatal(err)
		}

		want := http.StatusOK
		if attempt == 1 {
			want = http.StatusBadGateway
		}

		if resp.StatusCode != want || resp.ProtoMajor != 2 || reused != (attempt == 1) {
			t.Fatalf("attempt %d: status=%d protocol=%d reused=%v", attempt, resp.StatusCode, resp.ProtoMajor, reused)
		}

		ip := netip.MustParseAddr("192.0.2.10")

		f.gate.mu.Lock()
		f.gate.names[nameGrant{host: credentialTestHost, ip: ip}] = time.Now().Add(-time.Second)
		f.gate.names[nameGrant{host: credentialOtherHost, ip: ip}] = time.Now().Add(time.Minute)
		f.gate.grants[ip] = time.Now().Add(time.Minute)
		f.gate.mu.Unlock()
	}

	if f.requests.Load() != 1 {
		t.Fatalf("upstream requests=%d, want 1", f.requests.Load())
	}

	if f.dials.Load() != 1 {
		t.Fatalf("upstream dials=%d, want 1", f.dials.Load())
	}
}

func TestCredentialOnlyConfiguredNameGrants(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{egressAll, egressHostnames} {
		for _, withoutRules := range []bool{false, true} {
			f := newRuntimeCredentialFixture(t, mode, withoutRules)
			g := f.gate
			g.mu.Lock()
			clear(g.names)
			clear(g.grants)
			g.mu.Unlock()

			now := time.Now()
			g.remember(grantAnswer(t, "unrelated.test.", 1, "unrelated.test. 60 IN A 192.0.2.20"), now)
			g.remember(grantAnswer(t, credentialTestHost+".", 1, credentialTestHost+". 60 IN A 192.0.2.21"), now)

			want := 1
			if withoutRules {
				want = 0
			}

			if len(g.names) != want {
				t.Errorf("mode=%s no rules=%v: name grants=%d want %d", mode, withoutRules, len(g.names), want)
			}

			if mode == egressHostnames && !g.allows(netip.MustParseAddr("192.0.2.20"), now) {
				t.Error("ordinary IP grant lost")
			}

			if mode == egressAll && len(g.grants) != 0 {
				t.Error("all mode stored IP grants")
			}
		}
	}
}

func TestCredentialHTTP1ResponseFraming(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, wire, body, closeHeader string }{
		{"length", "HTTP/1.1 200 OK\r\nConnection: close, X-Remove\r\nX-Remove: hop\r\n" +
			"Close: hop\r\nContent-Length: 2\r\n\r\nok", "ok", ""},
		{"chunked after hints", "HTTP/1.1 103 Early Hints\r\nLink: </test>\r\n\r\nHTTP/1.1 200 OK\r\n" +
			"Connection: keep-alive\r\nConnection: Close, x-remove\r\nX-Remove: hop\r\n" +
			"Transfer-Encoding: chunked\r\n\r\n2\r\nok\r\n0\r\n\r\n", "ok", ""},
		{"EOF", "HTTP/1.1 200 OK\r\nConnection: close, X-Remove\r\nX-Remove: hop\r\n\r\nok", "ok", ""},
		{"ordinary header", "HTTP/1.1 200 OK\r\nClose: retained\r\nContent-Length: 2\r\n\r\nok", "ok", "retained"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				conn, buffer, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()

				_, _ = buffer.WriteString(tc.wire)
				_ = buffer.Flush()
			}))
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

			response, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()

			body, err := io.ReadAll(response.Body)
			if err != nil || string(body) != tc.body {
				t.Fatal("response framing changed")
			}

			stripCredentialHopHeaders(response.Header)

			if response.Header.Get("X-Remove") != "" {
				t.Error("nominated header survived")
			}

			if response.Header.Get("Close") != tc.closeHeader {
				t.Error("Close header nomination was not respected")
			}
		})
	}
}
