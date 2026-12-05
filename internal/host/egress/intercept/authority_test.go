//nolint:goconst // Repeated literals keep parser fixtures readable as wire examples.
package intercept

import (
	"net/http"
	"net/netip"
	"testing"
)

var testDestination = netip.MustParseAddrPort("192.0.2.10:443")

func TestValidateAuthority(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		authority string
		sni       string
		dest      netip.AddrPort
		wantErr   bool
	}{
		{name: "name", authority: "credential.test", sni: "credential.test", dest: testDestination},
		{name: "case insensitive", authority: "Credential.Test", sni: "credential.test", dest: testDestination},
		{name: "explicit 443", authority: "credential.test:443", sni: "credential.test", dest: testDestination},
		{name: "A-label", authority: "xn--bcher-kva.test", sni: "xn--bcher-kva.test", dest: testDestination},
		{name: "empty", authority: "", sni: "credential.test", dest: testDestination, wantErr: true},
		{name: "wrong name", authority: "other.test", sni: "credential.test", dest: testDestination, wantErr: true},
		{
			name:      "wrong authority port",
			authority: "credential.test:8443",
			sni:       "credential.test",
			dest:      testDestination,
			wantErr:   true,
		},
		{
			name:      "wrong destination port",
			authority: "credential.test",
			sni:       "credential.test",
			dest:      netip.MustParseAddrPort("192.0.2.10:8443"),
			wantErr:   true,
		},
		{
			name:      "userinfo",
			authority: "user@credential.test",
			sni:       "credential.test",
			dest:      testDestination,
			wantErr:   true,
		},
		{name: "unicode", authority: "bücher.test", sni: "xn--bcher-kva.test", dest: testDestination, wantErr: true},
		{name: "IP", authority: "192.0.2.10", sni: "credential.test", dest: testDestination, wantErr: true},
		{name: "IPv6", authority: "[2001:db8::1]", sni: "credential.test", dest: testDestination, wantErr: true},
		{
			name:      "trailing dot",
			authority: "credential.test.",
			sni:       "credential.test",
			dest:      testDestination,
			wantErr:   true,
		},
		{
			name:      "empty label",
			authority: "credential..test",
			sni:       "credential.test",
			dest:      testDestination,
			wantErr:   true,
		},
		{
			name:      "malformed port",
			authority: "credential.test:",
			sni:       "credential.test",
			dest:      testDestination,
			wantErr:   true,
		},
		{
			name:      "signed port",
			authority: "credential.test:+443",
			sni:       "credential.test",
			dest:      testDestination,
			wantErr:   true,
		},
		{name: "invalid destination", authority: "credential.test", sni: "credential.test", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateAuthority(tt.authority, tt.sni, tt.dest)
			if (err != nil) != tt.wantErr {
				t.Fatalf(
					"ValidateAuthority(%q, %q, %v) error = %v, want error %t",
					tt.authority,
					tt.sni,
					tt.dest,
					err,
					tt.wantErr,
				)
			}
		})
	}
}

func TestValidateH1Head(t *testing.T) {
	t.Parallel()

	const valid = "GET /path?q=1 HTTP/1.1\r\nHost: credential.test\r\n\r\n"

	tests := []struct {
		name    string
		head    string
		wantErr bool
	}{
		{name: "valid", head: valid},
		{name: "fixed body", head: "POST / HTTP/1.1\r\nHost: credential.test\r\nContent-Length: 1048576\r\n\r\n"},
		{name: "chunked body", head: "POST / HTTP/1.1\r\nHost: credential.test\r\nTransfer-Encoding: chunked\r\n\r\n"},
		{name: "explicit port", head: "GET / HTTP/1.1\r\nHost: credential.test:443\r\n\r\n"},
		{
			name:    "absolute form",
			head:    "GET https://credential.test/ HTTP/1.1\r\nHost: credential.test\r\n\r\n",
			wantErr: true,
		},
		{
			name:    "authority form",
			head:    "CONNECT credential.test:443 HTTP/1.1\r\nHost: credential.test\r\n\r\n",
			wantErr: true,
		},
		{name: "asterisk form", head: "OPTIONS * HTTP/1.1\r\nHost: credential.test\r\n\r\n", wantErr: true},
		{name: "HTTP 1.0", head: "GET / HTTP/1.0\r\nHost: credential.test\r\n\r\n", wantErr: true},
		{name: "missing Host", head: "GET / HTTP/1.1\r\nAccept: */*\r\n\r\n", wantErr: true},
		{
			name:    "duplicate Host",
			head:    "GET / HTTP/1.1\r\nHost: credential.test\r\nHost: credential.test\r\n\r\n",
			wantErr: true,
		},
		{
			name:    "conflicting Host",
			head:    "GET / HTTP/1.1\r\nHost: credential.test\r\nHost: other.test\r\n\r\n",
			wantErr: true,
		},
		{name: "userinfo", head: "GET / HTTP/1.1\r\nHost: user@credential.test\r\n\r\n", wantErr: true},
		{name: "malformed port", head: "GET / HTTP/1.1\r\nHost: credential.test:not-a-port\r\n\r\n", wantErr: true},
		{
			name: "request trailer",
			head: "POST / HTTP/1.1\r\nHost: credential.test\r\n" +
				"Trailer: X-Later\r\nTransfer-Encoding: chunked\r\n\r\n",
			wantErr: true,
		},
		{
			name:    "upgrade",
			head:    "GET / HTTP/1.1\r\nHost: credential.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n",
			wantErr: true,
		},
		{
			name:    "upgrade without nomination",
			head:    "GET / HTTP/1.1\r\nHost: credential.test\r\nUpgrade: websocket\r\n\r\n",
			wantErr: true,
		},
		{
			name: "ambiguous framing",
			head: "POST / HTTP/1.1\r\nHost: credential.test\r\n" +
				"Content-Length: 1\r\nTransfer-Encoding: chunked\r\n\r\n",
			wantErr: true,
		},
		{
			name:    "duplicate content length",
			head:    "POST / HTTP/1.1\r\nHost: credential.test\r\nContent-Length: 1\r\nContent-Length: 1\r\n\r\n",
			wantErr: true,
		},
		{
			name:    "unsupported transfer encoding",
			head:    "POST / HTTP/1.1\r\nHost: credential.test\r\nTransfer-Encoding: gzip\r\n\r\n",
			wantErr: true,
		},
		{name: "folded header", head: "GET / HTTP/1.1\r\nHost: credential.test\r\n folded\r\n\r\n", wantErr: true},
		{name: "bare LF", head: "GET / HTTP/1.1\nHost: credential.test\n\n", wantErr: true},
		{name: "incomplete", head: "GET / HTTP/1.1\r\nHost: credential.test\r\n", wantErr: true},
		{name: "wrong name", head: "GET / HTTP/1.1\r\nHost: other.test\r\n\r\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateH1Head([]byte(tt.head), "credential.test", testDestination)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateH1Head() error = %v, want error %t", err, tt.wantErr)
			}
		})
	}
}

func TestValidateH2(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		authority string
		scheme    string
		header    http.Header
		wantErr   bool
	}{
		{name: "valid", authority: "credential.test", scheme: "https", header: http.Header{"Accept": {"*/*"}}},
		{name: "missing authority", scheme: "https", header: http.Header{}, wantErr: true},
		{name: "wrong authority", authority: "other.test", scheme: "https", header: http.Header{}, wantErr: true},
		{name: "HTTP scheme", authority: "credential.test", scheme: "http", header: http.Header{}, wantErr: true},
		{
			name:      "regular Host",
			authority: "credential.test",
			scheme:    "https",
			header:    http.Header{"Host": {"credential.test"}},
			wantErr:   true,
		},
		{
			name:      "lowercase regular Host",
			authority: "credential.test",
			scheme:    "https",
			header:    http.Header{"host": {"credential.test"}},
			wantErr:   true,
		},
		{
			name:      "request trailer",
			authority: "credential.test",
			scheme:    "https",
			header:    http.Header{"Trailer": {"X-Later"}},
			wantErr:   true,
		},
		{
			name:      "upgrade",
			authority: "credential.test",
			scheme:    "https",
			header:    http.Header{"Upgrade": {"websocket"}},
			wantErr:   true,
		},
		{
			name:      "ambiguous framing",
			authority: "credential.test",
			scheme:    "https",
			header:    http.Header{"Content-Length": {"1"}, "Transfer-Encoding": {"chunked"}},
			wantErr:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateH2(tt.authority, tt.scheme, tt.header, "credential.test", testDestination)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateH2() error = %v, want error %t", err, tt.wantErr)
			}
		})
	}
}

func FuzzValidateAuthority(f *testing.F) {
	f.Add("credential.test", "credential.test", "192.0.2.10:443")
	f.Add("credential.test:443", "credential.test", "[2001:db8::10]:443")
	f.Add("user@credential.test", "credential.test", "192.0.2.10:443")
	f.Add("bücher.test", "xn--bcher-kva.test", "192.0.2.10:443")
	f.Fuzz(func(t *testing.T, authority, sni, destination string) {
		dest, err := netip.ParseAddrPort(destination)
		if err != nil {
			dest = netip.AddrPort{}
		}

		if ValidateAuthority(authority, sni, dest) != nil {
			return
		}

		host, port, err := splitAuthority(authority)
		if err != nil {
			t.Fatalf("accepted authority no longer parses: %v", err)
		}

		if port != 443 || !dest.IsValid() || dest.Port() != 443 {
			t.Fatalf("accepted non-HTTPS authority %q or destination %v", authority, dest)
		}

		if err := validateDNSName(host); err != nil {
			t.Fatalf("accepted invalid DNS name %q: %v", host, err)
		}
	})
}

func FuzzValidateH1Head(f *testing.F) {
	f.Add([]byte("GET / HTTP/1.1\r\nHost: credential.test\r\n\r\n"))
	f.Add([]byte("GET https://credential.test/ HTTP/1.1\r\nHost: credential.test\r\n\r\n"))
	f.Add([]byte("POST / HTTP/1.1\r\nHost: credential.test\r\nContent-Length: 1\r\nTransfer-Encoding: chunked\r\n\r\n"))
	f.Add([]byte("GET / HTTP/1.1\r\nHost: credential.test\r\nHost: other.test\r\n\r\n"))
	f.Fuzz(func(t *testing.T, head []byte) {
		if len(head) > maxRequestHeaderBytes+1 {
			return
		}

		if ValidateH1Head(head, "credential.test", testDestination) != nil {
			return
		}

		parsed, err := parseH1Head(head)
		if err != nil {
			t.Fatalf("accepted head no longer parses: %v", err)
		}

		if parsed.method == http.MethodConnect || parsed.target == "" || parsed.authority == "" {
			t.Fatalf(
				"accepted unsupported head: method=%q target=%q authority=%q",
				parsed.method,
				parsed.target,
				parsed.authority,
			)
		}
	})
}
