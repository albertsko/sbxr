package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/protocol"
	"github.com/zalando/go-keyring"
)

// Gateway owns the per-VM authority, audit log and virtual DNS addresses.
type Gateway struct {
	mu        sync.Mutex
	names     map[netip.Addr]string
	addresses map[string]netip.Addr
	file      *os.File
	dir       string
	ca        tls.Certificate
	public    []byte
	audit     *log.Logger
}

// Open loads one host VM authority.
func Open(dir string) (*Gateway, error) {
	ca, err := tls.LoadX509KeyPair(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key"))
	if err != nil {
		return nil, fmt.Errorf("load authority: %w", err)
	}

	public, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return nil, fmt.Errorf("read CA: %w", err)
	}

	file, err := os.OpenFile(filepath.Join(dir, "audit.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open audit log: %w", err)
	}

	return &Gateway{mu: sync.Mutex{}, file: file, names: make(map[netip.Addr]string), addresses: make(map[string]netip.Addr), dir: dir, ca: ca, public: public, audit: log.New(file, "", log.LUTC|log.LstdFlags)}, nil
}

// Serve accepts requests on the private egress socket.
func (g *Gateway) Serve(ctx context.Context, l net.Listener) error {
	defer func() { _ = g.file.Close() }()

	server := &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 64 << 10}

	go func() { <-ctx.Done(); _ = server.Close() }()

	if err := server.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve egress: %w", err)
	}

	return nil
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.Host == "sbxr.internal" && r.URL.Path == "/ca.crt" {
		_, _ = w.Write(g.public)
		return
	}

	if r.Method == http.MethodGet && r.Host == "sbxr.internal" {
		switch r.URL.Path {
		case "/time":
			_, _ = fmt.Fprintln(w, time.Now().Unix())
			return
		case "/port-base":
			b, err := os.ReadFile(filepath.Join(g.dir, "port-base"))
			if err != nil {
				http.Error(w, "port range unavailable", http.StatusInternalServerError)
				return
			}

			_, _ = w.Write(b)

			return
		case "/shares":
			b, err := os.ReadFile(filepath.Join(g.dir, "host.json"))

			var params protocol.Params
			if err != nil || json.Unmarshal(b, &params) != nil {
				http.Error(w, "invalid share configuration", http.StatusInternalServerError)
				return
			}

			_ = json.NewEncoder(w).Encode(params.Shares)

			return
		}
	}

	secure := r.Method == http.MethodConnect

	target := r.URL
	if secure {
		target = &url.URL{Scheme: "https", Host: r.Host}
	} else if target.Scheme != "http" || target.Host == "" {
		http.Error(w, "expected HTTP proxy request", http.StatusBadRequest)
		return
	}

	name := strings.ToLower(target.Hostname())

	port := target.Port()
	if port == "" {
		if secure {
			port = "443"
		} else {
			port = "80"
		}
	}

	p, err := loadPolicy(filepath.Join(g.dir, "egress.json"))
	if err != nil {
		http.Error(w, "invalid host egress.json", http.StatusServiceUnavailable)
		return
	}

	ip, err := p.resolve(r.Context(), name)
	if err != nil {
		g.audit.Printf("deny destination=%q port=%q", name, port)
		http.Error(w, "egress denied: edit this host VM's egress.json", http.StatusForbidden)

		return
	}

	g.audit.Printf("allow destination=%q ip=%s port=%q", name, ip, port)

	address := net.JoinHostPort(ip.String(), port)

	if secure {
		if _, err := netip.ParseAddr(name); err == nil {
			g.tunnel(w, r, address)
			return
		}

		g.connect(w, r, target, name, address, p)

		return
	}

	g.forward(w, r, target, address, p, false)
}

func (g *Gateway) forward(w http.ResponseWriter, r *http.Request, target *url.URL, address string, p policy, secure bool) {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", address)
	}, DisableKeepAlives: true, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 2 * time.Minute}
	defer tr.CloseIdleConnections()

	if secure {
		for _, v := range p.Credentials {
			if v.Domain != target.Hostname() || (target.Port() != "" && target.Port() != "443") || v.Placeholder == "" || r.Header.Get("Authorization") != "Bearer "+v.Placeholder {
				continue
			}

			var secret string
			if v.Environment != "" && v.KeychainAccount == "" {
				secret = os.Getenv(v.Environment)
			} else if v.Environment == "" && v.KeychainAccount != "" {
				value, err := keyring.Get("sbxr/"+filepath.Base(g.dir), v.KeychainAccount)
				if err == nil {
					secret = value
				}
			}

			if secret == "" {
				http.Error(w, "host credential unavailable", http.StatusBadGateway)
				return
			}

			r.Header.Set("Authorization", "Bearer "+secret)
			g.audit.Printf("inject destination=%q", v.Domain)
		}
	}

	proxy := httputil.ReverseProxy{Transport: tr, Rewrite: func(pr *httputil.ProxyRequest) {
		pr.Out.URL.Scheme = target.Scheme
		pr.Out.URL.Host = target.Host
		pr.Out.Host = target.Host
	}, ErrorLog: log.New(io.Discard, "", 0), ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
		http.Error(w, "upstream connection failed", http.StatusBadGateway)
	}}
	proxy.ServeHTTP(w, r)
}

func (g *Gateway) connect(w http.ResponseWriter, r *http.Request, target *url.URL, name, address string, p policy) {
	cert, err := leaf(g.ca, name)
	if err != nil {
		http.Error(w, "cannot sign destination certificate", http.StatusServiceUnavailable)
		return
	}

	c, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}

	defer func() { _ = c.Close() }()

	if buf.Reader.Buffered() != 0 {
		return
	}

	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	tc := tls.Server(c, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}})
	if err := tc.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return
	}

	if err := tc.HandshakeContext(r.Context()); err != nil {
		return
	}

	limited := &io.LimitedReader{R: tc, N: 64 << 10}

	req, err := http.ReadRequest(bufio.NewReader(limited))
	if err != nil {
		return
	}

	if req.Method == http.MethodConnect || req.URL.IsAbs() || !strings.EqualFold(req.Host, target.Host) && (!strings.EqualFold(req.Host, name) || target.Port() != "443") {
		return
	}

	limited.N = 1<<63 - 1

	if err := tc.SetDeadline(time.Now().Add(15 * time.Minute)); err != nil {
		return
	}

	out := &response{sent: false, conn: tc, header: make(http.Header)}
	g.forward(out, req.WithContext(r.Context()), target, address, p, true)

	_ = tc.CloseWrite()
}

type response struct {
	conn   net.Conn
	header http.Header
	sent   bool
}

func (w *response) Header() http.Header { return w.header }
func (w *response) WriteHeader(status int) {
	if w.sent {
		return
	}

	w.sent = true
	w.header.Set("Connection", "close")
	w.header.Del("Transfer-Encoding")
	_, _ = io.WriteString(w.conn, "HTTP/1.1 "+strconv.Itoa(status)+" "+http.StatusText(status)+"\r\n")
	_ = w.header.Write(w.conn)
	_, _ = io.WriteString(w.conn, "\r\n")
}

func (w *response) Write(data []byte) (int, error) {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}

	n, err := w.conn.Write(data)
	if err != nil {
		return n, fmt.Errorf("send TLS response: %w", err)
	}

	return n, nil
}

// tunnel handles numeric CONNECT destinations after address policy has approved the actual dial.
func (g *Gateway) tunnel(w http.ResponseWriter, r *http.Request, address string) {
	d := net.Dialer{Timeout: 10 * time.Second}

	upstream, err := d.DialContext(r.Context(), "tcp", address)
	if err != nil {
		http.Error(w, "upstream connection failed", http.StatusBadGateway)
		return
	}

	defer func() { _ = upstream.Close() }()

	downstream, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}

	defer func() { _ = downstream.Close() }()

	if _, err := io.WriteString(downstream, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	go func() {
		_, _ = io.Copy(upstream, buffered.Reader)
		if c, ok := upstream.(*net.TCPConn); ok {
			_ = c.CloseWrite()
		}
	}()

	_, _ = io.Copy(downstream, upstream)
}
