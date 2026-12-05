//nolint:goconst,paralleltest // Real socket tests run serially to keep security timeouts deterministic.
package intercept

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func TestProxyRejectsEveryUnsupportedH1WireShape(t *testing.T) {
	tests := []struct {
		name string
		head string
	}{
		{name: "authority mismatch", head: "GET / HTTP/1.1\r\nHost: other.test\r\n\r\n"},
		{name: "non-HTTPS port", head: "GET / HTTP/1.1\r\nHost: credential.test:8443\r\n\r\n"},
		{name: "absolute form", head: "GET https://credential.test/ HTTP/1.1\r\nHost: credential.test\r\n\r\n"},
		{name: "duplicate authority", head: "GET / HTTP/1.1\r\nHost: credential.test\r\nHost: credential.test\r\n\r\n"},
		{name: "CONNECT", head: "CONNECT credential.test:443 HTTP/1.1\r\nHost: credential.test\r\n\r\n"},
		{
			name: "upgrade",
			head: "GET / HTTP/1.1\r\nHost: credential.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n",
		},
		{
			name: "request trailers",
			head: "POST / HTTP/1.1\r\nHost: credential.test\r\nTransfer-Encoding: chunked\r\nTrailer: X-Later\r\n\r\n",
		},
		{
			name: "ambiguous framing",
			head: "POST / HTTP/1.1\r\nHost: credential.test\r\nContent-Length: 1\r\nTransfer-Encoding: chunked\r\n\r\n",
		},
		{name: "userinfo", head: "GET / HTTP/1.1\r\nHost: user@credential.test\r\n\r\n"},
		{name: "malformed port", head: "GET / HTTP/1.1\r\nHost: credential.test:not-a-port\r\n\r\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newProxyFixture(t, nil, nil)

			conn := fixture.dialTLS(t, "http/1.1")
			if _, err := io.WriteString(conn, tt.head); err != nil {
				t.Fatal(err)
			}

			response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodGet})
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

func TestProxyRejectsH1HeaderAboveConfiguredLimit(t *testing.T) {
	fixture := newProxyFixture(t, nil, func(opts *Options) {
		opts.MaxHeaderBytes = 256
	})
	conn := fixture.dialTLS(t, "http/1.1")

	request := "GET / HTTP/1.1\r\nHost: credential.test\r\nX-Large: " + strings.Repeat("a", 300) + "\r\n\r\n"
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}

	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodGet})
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

func TestProxyRejectsUndeclaredH1TrailersOnWire(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)

		w.WriteHeader(http.StatusNoContent)
	})
	fixture := newProxyFixture(t, handler, nil)

	conn := fixture.dialTLS(t, "http/1.1")
	if err := conn.SetDeadline(time.Now().Add(spikeTimeout)); err != nil {
		t.Fatal(err)
	}

	request := "POST / HTTP/1.1\r\nHost: credential.test\r\nTransfer-Encoding: chunked\r\n\r\n" +
		"1\r\na\r\n0\r\nX-Later: on-wire\r\n\r\n"
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}

	if _, err := io.Copy(io.Discard, conn); err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatal("connection remained open after an undeclared request trailer")
		}
	}
}

func TestProxyStreamsBodyWithoutSizeLimit(t *testing.T) {
	bodyBytes := make(chan int64, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n, err := io.Copy(io.Discard, req.Body)
		if err == nil {
			bodyBytes <- n
		}

		w.WriteHeader(http.StatusNoContent)
	})
	fixture := newProxyFixture(t, handler, nil)
	conn := fixture.dialTLS(t, "http/1.1")

	const size = 1 << 20

	head := "POST /body HTTP/1.1\r\nHost: credential.test\r\nContent-Length: 1048576\r\n\r\n"
	if _, err := io.WriteString(conn, head); err != nil {
		t.Fatal(err)
	}

	if _, err := io.CopyN(conn, zeroReader{}, size); err != nil {
		t.Fatal(err)
	}

	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusNoContent {
		t.Errorf("status = %d, want %d", response.StatusCode, http.StatusNoContent)
	}

	select {
	case got := <-bodyBytes:
		if got != size {
			t.Errorf("upstream body bytes = %d, want %d", got, size)
		}
	case <-time.After(spikeTimeout):
		t.Fatal("upstream did not finish streaming the request body")
	}
}

func TestProxyRejectsEveryUnsupportedH2WireShape(t *testing.T) {
	base := []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "credential.test"},
		{Name: ":path", Value: "/"},
	}

	tests := []struct {
		name   string
		fields []hpack.HeaderField
	}{
		{name: "missing authority", fields: []hpack.HeaderField{
			{Name: ":method", Value: http.MethodGet},
			{Name: ":scheme", Value: "https"},
			{Name: ":path", Value: "/"},
		}},
		{name: "regular Host", fields: appendFields(base, hpack.HeaderField{Name: "host", Value: "credential.test"})},
		{name: "duplicate pseudo-header", fields: []hpack.HeaderField{
			{Name: ":method", Value: http.MethodGet},
			{Name: ":scheme", Value: "https"},
			{Name: ":authority", Value: "credential.test"},
			{Name: ":authority", Value: "credential.test"},
			{Name: ":path", Value: "/"},
		}},
		{name: "HTTP scheme", fields: replaceField(base, ":scheme", "http")},
		{name: "authority mismatch", fields: replaceField(base, ":authority", "other.test")},
		{name: "non-HTTPS port", fields: replaceField(base, ":authority", "credential.test:8443")},
		{name: "userinfo", fields: replaceField(base, ":authority", "user@credential.test")},
		{name: "malformed port", fields: replaceField(base, ":authority", "credential.test:not-a-port")},
		{name: "CONNECT", fields: replaceField(base, ":method", http.MethodConnect)},
		{name: "extended CONNECT", fields: []hpack.HeaderField{
			{Name: ":method", Value: http.MethodConnect},
			{Name: ":scheme", Value: "https"},
			{Name: ":authority", Value: "credential.test"},
			{Name: ":path", Value: "/"},
			{Name: ":protocol", Value: "websocket"},
		}},
		{name: "absolute path", fields: replaceField(base, ":path", "https://credential.test/")},
		{
			name:   "request trailer declaration",
			fields: appendFields(base, hpack.HeaderField{Name: "trailer", Value: "x-later"}),
		},
		{name: "upgrade", fields: appendFields(base,
			hpack.HeaderField{Name: "connection", Value: "upgrade"},
			hpack.HeaderField{Name: "upgrade", Value: "websocket"},
		)},
		{name: "ambiguous framing", fields: appendFields(base,
			hpack.HeaderField{Name: "content-length", Value: "1"},
			hpack.HeaderField{Name: "transfer-encoding", Value: "chunked"},
		)},
		{name: "duplicate content length", fields: appendFields(base,
			hpack.HeaderField{Name: "content-length", Value: "1"},
			hpack.HeaderField{Name: "content-length", Value: "1"},
		)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newProxyFixture(t, nil, nil)
			client := newRawH2Client(t, fixture)
			client.writeHeaders(t, 1, true, tt.fields...)
			client.wantConnectionClosed(t)

			if fixture.upstreamCount.Load() != 0 {
				t.Errorf("upstream requests = %d, want 0", fixture.upstreamCount.Load())
			}
		})
	}
}

func TestProxyRejectsRawH2Trailers(t *testing.T) {
	fixture := newProxyFixture(t, nil, nil)
	client := newRawH2Client(t, fixture)
	client.writeHeaders(t, 1, false,
		hpack.HeaderField{Name: ":method", Value: http.MethodPost},
		hpack.HeaderField{Name: ":scheme", Value: "https"},
		hpack.HeaderField{Name: ":authority", Value: "credential.test"},
		hpack.HeaderField{Name: ":path", Value: "/"},
	)
	client.writeHeaders(t, 1, true,
		hpack.HeaderField{Name: "x-hidden-trailer", Value: "on-wire"},
	)
	client.wantConnectionClosed(t)
}

func TestProxyHandlesH2ContinuationFrames(t *testing.T) {
	base := []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "credential.test"},
		{Name: ":path", Value: "/continued"},
	}

	t.Run("valid request reaches upstream", func(t *testing.T) {
		fixture := newProxyFixture(t, nil, nil)
		client := newRawH2Client(t, fixture)
		client.writeSplitHeaders(t, 1, true, base...)

		record := fixture.nextRecord(t)
		if record.path != "/continued" {
			t.Errorf("upstream path = %q, want /continued", record.path)
		}
	})

	t.Run("invalid request closes connection", func(t *testing.T) {
		fixture := newProxyFixture(t, nil, nil)
		client := newRawH2Client(t, fixture)
		client.writeSplitHeaders(t, 1, true,
			appendFields(base, hpack.HeaderField{Name: "host", Value: "credential.test"})...,
		)
		client.wantConnectionClosed(t)

		if fixture.upstreamCount.Load() != 0 {
			t.Errorf("upstream requests = %d, want 0", fixture.upstreamCount.Load())
		}
	})
}

func TestProxyH2AuthorityMismatchClosesConcurrentStreams(t *testing.T) {
	upstreamStarted := make(chan struct{})
	upstreamCanceled := make(chan struct{})
	handler := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		close(upstreamStarted)
		<-req.Context().Done()
		close(upstreamCanceled)
	})
	fixture := newProxyFixture(t, handler, nil)
	client := newRawH2Client(t, fixture)

	client.writeHeaders(t, 1, true,
		hpack.HeaderField{Name: ":method", Value: http.MethodGet},
		hpack.HeaderField{Name: ":scheme", Value: "https"},
		hpack.HeaderField{Name: ":authority", Value: "credential.test"},
		hpack.HeaderField{Name: ":path", Value: "/block"},
	)
	waitClosed(t, upstreamStarted, "concurrent upstream request did not start")
	client.writeHeaders(t, 3, true,
		hpack.HeaderField{Name: ":method", Value: http.MethodGet},
		hpack.HeaderField{Name: ":scheme", Value: "https"},
		hpack.HeaderField{Name: ":authority", Value: "other.test"},
		hpack.HeaderField{Name: ":path", Value: "/mismatch"},
	)
	client.wantConnectionClosed(t)
	waitClosed(t, upstreamCanceled, "authority mismatch did not cancel concurrent stream")

	if fixture.upstreamCount.Load() != 1 {
		t.Errorf("upstream requests = %d, want only the admitted concurrent request", fixture.upstreamCount.Load())
	}
}

func TestProxyRejectsH2HeaderAboveConfiguredLimit(t *testing.T) {
	fixture := newProxyFixture(t, nil, func(opts *Options) {
		opts.MaxHeaderBytes = 256
	})
	client := newRawH2Client(t, fixture)
	client.writeHeaders(t, 1, true,
		hpack.HeaderField{Name: ":method", Value: http.MethodGet},
		hpack.HeaderField{Name: ":scheme", Value: "https"},
		hpack.HeaderField{Name: ":authority", Value: "credential.test"},
		hpack.HeaderField{Name: ":path", Value: "/"},
		hpack.HeaderField{Name: "x-large", Value: strings.Repeat("a", 300)},
	)
	client.wantConnectionClosed(t)

	if fixture.upstreamCount.Load() != 0 {
		t.Errorf("upstream requests = %d, want 0", fixture.upstreamCount.Load())
	}
}

func TestProxyEnforcesH2StreamLimit(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusNoContent)
	})
	fixture := newProxyFixture(t, handler, func(opts *Options) {
		opts.MaxStreams = 1
	})
	client := newRawH2Client(t, fixture)
	client.writeHeaders(t, 1, true,
		hpack.HeaderField{Name: ":method", Value: http.MethodGet},
		hpack.HeaderField{Name: ":scheme", Value: "https"},
		hpack.HeaderField{Name: ":authority", Value: "credential.test"},
		hpack.HeaderField{Name: ":path", Value: "/one"},
	)
	waitClosed(t, started, "first HTTP/2 stream did not start")
	client.writeHeaders(t, 3, true,
		hpack.HeaderField{Name: ":method", Value: http.MethodGet},
		hpack.HeaderField{Name: ":scheme", Value: "https"},
		hpack.HeaderField{Name: ":authority", Value: "credential.test"},
		hpack.HeaderField{Name: ":path", Value: "/two"},
	)
	client.wantReset(t, 3)
	close(release)
}

type rawH2Client struct {
	conn    net.Conn
	framer  *http2.Framer
	encoder *hpack.Encoder
	block   bytes.Buffer
}

func newRawH2Client(t *testing.T, fixture *proxyFixture) *rawH2Client {
	t.Helper()

	conn := fixture.dialTLS(t, "h2")
	if err := conn.SetDeadline(time.Now().Add(spikeTimeout)); err != nil {
		t.Fatal(err)
	}

	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}

	framer := http2.NewFramer(conn, conn)
	if err := framer.WriteSettings(); err != nil {
		t.Fatal(err)
	}

	client := &rawH2Client{conn: conn, framer: framer}
	client.encoder = hpack.NewEncoder(&client.block)

	return client
}

func (c *rawH2Client) writeHeaders(t *testing.T, streamID uint32, endStream bool, fields ...hpack.HeaderField) {
	t.Helper()

	c.block.Reset()

	for _, field := range fields {
		if err := c.encoder.WriteField(field); err != nil {
			t.Fatal(err)
		}
	}

	if err := c.framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID:      streamID,
		BlockFragment: bytes.Clone(c.block.Bytes()),
		EndStream:     endStream,
		EndHeaders:    true,
	}); err != nil {
		t.Fatal(err)
	}
}

func (c *rawH2Client) writeSplitHeaders(t *testing.T, streamID uint32, endStream bool, fields ...hpack.HeaderField) {
	t.Helper()

	c.block.Reset()

	for _, field := range fields {
		if err := c.encoder.WriteField(field); err != nil {
			t.Fatal(err)
		}
	}

	block := bytes.Clone(c.block.Bytes())
	if len(block) < 2 {
		t.Fatal("encoded header block is too short to split")
	}

	split := len(block) / 2
	if err := c.framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID:      streamID,
		BlockFragment: block[:split],
		EndStream:     endStream,
		EndHeaders:    false,
	}); err != nil {
		t.Fatal(err)
	}

	if err := c.framer.WriteContinuation(streamID, true, block[split:]); err != nil {
		t.Fatal(err)
	}
}

func (c *rawH2Client) wantConnectionClosed(t *testing.T) {
	t.Helper()

	for {
		frame, err := c.framer.ReadFrame()
		if err != nil {
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				t.Fatal("HTTP/2 connection remained open")
			}

			return
		}

		if _, ok := frame.(*http2.GoAwayFrame); ok {
			return
		}
	}
}

func (c *rawH2Client) wantReset(t *testing.T, streamID uint32) {
	t.Helper()

	for {
		frame, err := c.framer.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}

		reset, ok := frame.(*http2.RSTStreamFrame)
		if ok && reset.StreamID == streamID {
			return
		}
	}
}

func appendFields(base []hpack.HeaderField, fields ...hpack.HeaderField) []hpack.HeaderField {
	result := append([]hpack.HeaderField(nil), base...)
	return append(result, fields...)
}

func replaceField(base []hpack.HeaderField, name, value string) []hpack.HeaderField {
	result := append([]hpack.HeaderField(nil), base...)
	for index := range result {
		if result[index].Name == name {
			result[index].Value = value
			return result
		}
	}

	return append(result, hpack.HeaderField{Name: name, Value: value})
}

type zeroReader struct{}

func (zeroReader) Read(buffer []byte) (int, error) {
	clear(buffer)
	return len(buffer), nil
}
