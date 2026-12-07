package network

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/albertsko/sbxr/internal/host/secrets"
	"github.com/albertsko/sbxr/internal/vm"
)

func credentialHandler(
	rule vm.Credential,
	read func(context.Context, string) ([]byte, error),
	transport *http.Transport,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}

		if r.Host != rule.Host || r.URL.Host != "" && r.URL.Host != rule.Host {
			http.Error(w, "Misdirected Request", http.StatusMisdirectedRequest)
			return
		}

		if _, present := r.Header["Upgrade"]; present || connectionToken(r.Header, "upgrade") {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}

		value, err := read(r.Context(), rule.Secret)
		if err != nil || secrets.ValidateValue(value) != nil {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}

		rendered := strings.Replace(rule.Template, "{secret}", string(value), 1)
		if len(rendered) > 32<<10 || !credentialFieldValue(rendered) {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}

		request := r.Clone(r.Context())
		request.RequestURI = ""
		request.URL.Scheme = "https"
		request.URL.Host = rule.Host
		request.URL.User = nil
		request.Close = false
		request.Trailer = nil
		stripCredentialHopHeaders(request.Header)
		request.Header.Set(rule.Header, rendered)

		var upstream atomic.Pointer[credentialHTTP1Conn]

		trace := new(httptrace.ClientTrace)
		trace.GotConn = func(info httptrace.GotConnInfo) {
			conn, _ := info.Conn.(*credentialHTTP1Conn)
			upstream.Store(conn)
		}
		request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))

		response, err := transport.RoundTrip(request)
		if err != nil {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		defer func() { _ = response.Body.Close() }()

		if conn := upstream.Load(); conn != nil {
			if names := conn.nominated.Load(); names != nil {
				for _, name := range *names {
					response.Header.Del(name)
				}
			}
		}

		stripCredentialHopHeaders(response.Header)

		maps.Copy(w.Header(), response.Header)

		w.WriteHeader(response.StatusCode)

		if err := http.NewResponseController(w).Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
		// Flush each copy to preserve streaming, including upstreams without a content length.
		writer := credentialResponseWriter{ResponseWriter: w}
		if _, err := io.Copy(writer, response.Body); err != nil {
			panic(http.ErrAbortHandler)
		}
	})
}

func connectionToken(header http.Header, token string) bool {
	for _, value := range header.Values("Connection") {
		for part := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}

	return false
}

func stripCredentialHopHeaders(header http.Header) {
	for _, value := range header.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}

	for _, name := range []string{"Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		header.Del(name)
	}

	for name := range header {
		if strings.HasPrefix(strings.ToLower(name), "proxy-") {
			delete(header, name)
		}
	}
}

func credentialFieldValue(value string) bool {
	for _, b := range []byte(value) {
		if b < 0x20 || b == 0x7f {
			return false
		}
	}

	return true
}

type credentialResponseWriter struct{ http.ResponseWriter }

func (w credentialResponseWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if err == nil {
		err = http.NewResponseController(w.ResponseWriter).Flush()
	}

	return n, err //nolint:wrapcheck // Preserve the writer error for io.Copy.
}

// credentialH2Conn bounds a complete HEADERS/CONTINUATION sequence, including partial frames.
// The standard library exposes no HTTP/2 header-block deadline hook.
// Frame payloads remain opaque; the HTTP/2 server validates and decodes them.
type credentialH2Conn struct {
	*tls.Conn
	preface   int
	header    [9]byte
	offset    int
	remaining int
	block     bool
	endBlock  bool
}

func (c *credentialH2Conn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	if c.preface > 0 {
		if c.preface == 24 {
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		}

		n, err := c.Conn.Read(p[:min(len(p), c.preface)])
		c.preface -= n

		return n, err //nolint:wrapcheck // Preserve net.Conn read errors.
	}

	if c.remaining == 0 && c.offset == 0 {
		if err := c.nextFrame(); err != nil {
			return 0, err
		}
	}

	if c.offset < 9 {
		n := copy(p, c.header[c.offset:])
		c.offset += n
		c.finishFrame()

		return n, nil
	}

	n, err := c.Conn.Read(p[:min(len(p), c.remaining)])
	c.remaining -= n
	c.finishFrame()

	return n, err //nolint:wrapcheck // Preserve net.Conn read errors.
}

func (c *credentialH2Conn) nextFrame() error {
	if !c.block {
		_ = c.SetReadDeadline(time.Time{})
	}

	if _, err := io.ReadFull(c.Conn, c.header[:1]); err != nil {
		return err //nolint:wrapcheck // Preserve net.Conn read errors.
	}

	if !c.block {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	}

	if _, err := io.ReadFull(c.Conn, c.header[1:]); err != nil {
		return err //nolint:wrapcheck // Preserve net.Conn read errors.
	}

	c.remaining = int(c.header[0])<<16 | int(c.header[1])<<8 | int(c.header[2])

	kind := c.header[3]
	if kind == 1 {
		c.block = true
	}

	c.endBlock = (kind == 1 || kind == 9) && c.header[4]&4 != 0
	if !c.block {
		_ = c.SetReadDeadline(time.Time{})
	}

	return nil
}

func (c *credentialH2Conn) finishFrame() {
	if c.offset != 9 || c.remaining != 0 {
		return
	}

	c.offset = 0
	if c.endBlock {
		c.block = false
		c.endBlock = false
	}
}

// credentialHTTP1Conn observes response nominations without changing the bytes or Go's header budget.
// Upstream connections serve one request, so observation ends at the final response header.
type credentialHTTP1Conn struct {
	net.Conn
	header    []byte
	line      int
	final     bool
	nominated atomic.Pointer[[]string]
}

func (c *credentialHTTP1Conn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.observe(p[:n])

	return n, err //nolint:wrapcheck // Preserve net.Conn read errors for the HTTP transport.
}

func (c *credentialHTTP1Conn) observe(p []byte) {
	for len(p) > 0 && !c.final {
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			c.header = append(c.header, p...)
			return
		}

		c.header = append(c.header, p[:end+1]...)
		p = p[end+1:]
		line := c.header[c.line:]

		c.line = len(c.header)
		if !bytes.Equal(line, []byte("\r\n")) && !bytes.Equal(line, []byte("\n")) {
			continue
		}

		c.observeHeader()
		c.header = nil
		c.line = 0
	}
}

func (c *credentialHTTP1Conn) observeHeader() {
	reader := bufio.NewReader(bytes.NewReader(c.header))

	status, err := reader.ReadString('\n')
	if err != nil {
		return
	}

	fields := strings.Fields(status)
	if len(fields) < 2 {
		return
	}

	code, err := strconv.Atoi(fields[1])
	if err != nil {
		return
	}

	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		return
	}

	c.final = true

	header, err := textproto.NewReader(reader).ReadMIMEHeader()
	if err != nil {
		return // The transport owns validation and error reporting.
	}

	var names []string

	for _, value := range header.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			names = append(names, strings.TrimSpace(name))
		}
	}

	c.nominated.Store(&names)
}
