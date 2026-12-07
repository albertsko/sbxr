package network

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/vm"
)

const credentialResponseHost = "example.com"

func TestCredentialResponseHeaderBudget(t *testing.T) {
	t.Parallel()

	final := "HTTP/1.1 200 OK\r\nConnection: close, X-Remove\r\nX-Remove: hop\r\nContent-Length: 0\r\nX-Pad: "
	exact := final + strings.Repeat("a", (64<<10)-len(final)-4) + "\r\n\r\n"
	hints := "HTTP/1.1 103 Early Hints\r\nX-Pad: " + strings.Repeat("a", 40<<10) + "\r\n\r\n"

	many := "HTTP/1.1 200 OK\r\nConnection: close," + strings.Repeat(
		"X-Remove,",
		5000,
	) + "keep-alive\r\nX-Remove: hop\r\nContent-Length: 0\r\n\r\n"
	for _, tc := range []struct {
		name, wire string
		want       int
	}{
		{"exact 64 KiB", exact, http.StatusOK},
		{"over 64 KiB", strings.Replace(exact, "X-Pad: ", "X-Pad: a", 1), http.StatusBadGateway},
		{"no rewrite expansion", many, http.StatusOK},
		{
			"informational cumulative limit",
			hints + hints + "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n",
			http.StatusBadGateway,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			response := credentialWireResponse(t, tc.wire)
			if response.Code != tc.want {
				t.Fatalf("status=%d, want %d", response.Code, tc.want)
			}

			if response.Header().Get("X-Remove") != "" {
				t.Error("nominated response header survived")
			}
		})
	}
}

func credentialWireResponse(t *testing.T, wire string) *httptest.ResponseRecorder {
	t.Helper()

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()

		_, _ = buffer.WriteString(wire)
		_ = buffer.Flush()
	}))
	defer upstream.Close()

	tr := credentialTransport(
		credentialResponseHost,
		netip.MustParseAddrPort(upstream.Listener.Addr().String()),
		upstream.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		(&net.Dialer{}).DialContext,
	)

	tr.ForceAttemptHTTP2 = false
	defer tr.CloseIdleConnections()

	rule, err := (vm.Credential{Host: credentialResponseHost, Secret: credentialTestSecret}).Normalized()
	if err != nil {
		t.Fatal(err)
	}

	handler := credentialHandler(
		rule,
		func(context.Context, string) ([]byte, error) { return []byte("test-secret"), nil },
		tr,
	)
	response := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+credentialResponseHost+"/", nil)
	handler.ServeHTTP(response, req)

	return response
}

func TestCredentialResponseObservation(t *testing.T) {
	t.Parallel()

	wire := "HTTP/1.1 103 Early Hints\r\nConnection: X-Interim\r\n\r\n" +
		"HTTP/1.1 200 OK\r\nConnection: close,\r\n\tX-Remove\r\nConnection: X-Second\r\n" +
		"X-Remove: hop\r\nContent-Length: 4\r\n\r\nbody"

	left, right := net.Pipe()
	defer left.Close()

	defer right.Close()
	go func() { _, _ = io.WriteString(right, wire); _ = right.Close() }()

	conn := &credentialHTTP1Conn{Conn: left}

	var got strings.Builder

	buffer := make([]byte, 1)
	for {
		n, err := conn.Read(buffer)
		got.Write(buffer[:n])

		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}
	}

	if got.String() != wire {
		t.Fatal("observer changed upstream bytes")
	}

	names := conn.nominated.Load()
	if names == nil || !slices.Equal(*names, []string{"close", "X-Remove", "X-Second"}) {
		t.Fatal("observer did not retain only final response nominations")
	}
}
