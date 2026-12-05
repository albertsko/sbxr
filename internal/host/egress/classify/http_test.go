package classify

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

const (
	testHTTPDomain = "example.com"
	testIPv6Host   = "2001:db8::1"
)

func TestHTTPHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		request string
		want    string
		wantErr error
	}{
		{name: "origin form", request: "GET /path HTTP/1.1\r\nHost: example.com\r\n\r\n", want: testHTTPDomain},
		{
			name:    "host case and port",
			request: "POST / HTTP/1.1\r\nhOsT: Example.COM:8080\r\nContent-Length: 0\r\n\r\n",
			want:    "Example.COM",
		},
		{
			name:    "absolute form",
			request: "GET http://example.com/path HTTP/1.1\r\nHost: example.com\r\n\r\n",
			want:    testHTTPDomain,
		},
		{
			name:    "absolute explicit default port",
			request: "GET http://example.com:80/path HTTP/1.1\r\nHost: example.com\r\n\r\n",
			want:    testHTTPDomain,
		},
		{
			name:    "absolute host default port",
			request: "GET https://example.com/path HTTP/1.1\r\nHost: example.com:443\r\n\r\n",
			want:    testHTTPDomain,
		},
		{
			name:    "absolute trailing root",
			request: "GET http://example.com/path HTTP/1.1\r\nHost: example.com.\r\n\r\n",
			want:    testHTTPDomain,
		},
		{
			name:    "absolute HTTP 1.0 without Host",
			request: "GET http://example.com/path HTTP/1.0\r\n\r\n",
			want:    testHTTPDomain,
		},
		{name: "IPv6 Host", request: "GET / HTTP/1.1\r\nHost: [2001:0db8::1]:8443\r\n\r\n", want: testIPv6Host},
		{
			name:    "IPv6 absolute form",
			request: "GET https://[2001:db8::1]/ HTTP/1.1\r\nHost: [2001:0db8::1]:443\r\n\r\n",
			want:    testIPv6Host,
		},
		{
			name:    "CONNECT authority",
			request: "CONNECT [2001:db8::1]:443 HTTP/1.1\r\nHost: [2001:db8::1]:443\r\n\r\n",
			want:    testIPv6Host,
		},
		{name: "HTTP 1.0 without Host", request: "GET / HTTP/1.0\r\n\r\n"},
		{
			name:    "absolute host conflict",
			request: "GET http://example.com/ HTTP/1.1\r\nHost: other.example\r\n\r\n",
			wantErr: ErrNotHTTP,
		},
		{
			name:    "absolute port conflict",
			request: "GET http://example.com:8080/ HTTP/1.1\r\nHost: example.com:8081\r\n\r\n",
			wantErr: ErrNotHTTP,
		},
		{
			name:    "duplicate Host",
			request: "GET / HTTP/1.1\r\nHost: example.com\r\nhost: example.com\r\n\r\n",
			wantErr: ErrNotHTTP,
		},
		{name: "missing Host", request: "GET / HTTP/1.1\r\nUser-Agent: test\r\n\r\n", wantErr: ErrNotHTTP},
		{name: "unbracketed IPv6", request: "GET / HTTP/1.1\r\nHost: 2001:db8::1\r\n\r\n", wantErr: ErrNotHTTP},
		{name: "invalid port", request: "GET / HTTP/1.1\r\nHost: example.com:65536\r\n\r\n", wantErr: ErrNotHTTP},
		{name: "empty port", request: "GET / HTTP/1.1\r\nHost: example.com:\r\n\r\n", wantErr: ErrNotHTTP},
		{
			name:    "userinfo",
			request: "GET http://user@example.com/ HTTP/1.1\r\nHost: example.com\r\n\r\n",
			wantErr: ErrNotHTTP,
		},
		{
			name:    "folded Host",
			request: "GET / HTTP/1.1\r\nHost: example.com\r\n other.example\r\n\r\n",
			wantErr: ErrNotHTTP,
		},
		{name: "unsupported version", request: "GET / HTTP/2.0\r\nHost: example.com\r\n\r\n", wantErr: ErrNotHTTP},
		{name: "incomplete", request: "GET / HTTP/1.1\r\nHost: example.com\r\n", wantErr: ErrIncomplete},
		{name: "bare LF", request: "GET / HTTP/1.1\nHost: example.com\n\n", wantErr: ErrNotHTTP},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := HTTPHost([]byte(tt.request))
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("HTTPHost() error = %v, want %v", err, tt.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if got != tt.want {
				t.Errorf("HTTPHost() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestHTTPHostBounded(t *testing.T) {
	t.Parallel()

	input := bytes.Repeat([]byte{'A'}, maxInputSize+1)
	if _, err := HTTPHost(input); !errors.Is(err, ErrNotHTTP) {
		t.Errorf("HTTPHost() error = %v, want %v", err, ErrNotHTTP)
	}
}

func FuzzHTTPHost(f *testing.F) {
	for _, seed := range []string{
		"GET / HTTP/1.1\r\nHost: example.com\r\n\r\n",
		"GET http://example.com/path HTTP/1.1\r\nHost: example.com:80\r\n\r\n",
		"GET / HTTP/1.1\r\nHost: [2001:db8::1]:443\r\n\r\n",
		"GET / HTTP/1.1\r\nHost: a.example\r\nHost: b.example\r\n\r\n",
		"GET / HTTP/1.1\r\nHost: example.com\r\n",
		"",
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, input []byte) {
		host, err := HTTPHost(input)
		if err != nil {
			if !errors.Is(err, ErrIncomplete) && !errors.Is(err, ErrNotHTTP) {
				t.Fatalf("HTTPHost() returned unexpected error: %v", err)
			}

			return
		}

		if len(host) > maxInputSize {
			t.Fatalf("HTTPHost() returned %d-byte host", len(host))
		}

		if strings.IndexFunc(host, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
			t.Fatalf("HTTPHost() returned host with a control character: %q", host)
		}

		again, againErr := HTTPHost(input)
		if againErr != nil || again != host {
			t.Fatalf("HTTPHost() is not deterministic: first (%q, %v), second (%q, %v)", host, err, again, againErr)
		}
	})
}
