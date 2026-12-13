package httpsproxy

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strings"
	"time"
)

type singleListener struct {
	conn     net.Conn
	done     chan struct{}
	accepted bool
}

func (l *singleListener) Addr() net.Addr { return l.conn.LocalAddr() }
func (l *singleListener) Close() error   { return nil }
func (l *singleListener) Accept() (net.Conn, error) {
	if l.accepted {
		<-l.done
		return nil, net.ErrClosed
	}

	l.accepted = true

	return l.conn, nil
}

func (p *Proxy) serve(ctx context.Context, conn *tls.Conn, addr netip.AddrPort) {
	listener := &singleListener{conn: conn, done: make(chan struct{}), accepted: false}
	host := conn.ConnectionState().ServerName

	var server http.Server

	server.BaseContext = func(net.Listener) context.Context { return ctx }
	server.ReadHeaderTimeout = handshakeTimeout
	server.IdleTimeout = time.Minute
	server.ErrorLog = log.New(io.Discard, "", 0)
	server.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed || state == http.StateHijacked {
			close(listener.done)
		}
	}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.request(w, r, host, addr)
	})
	_ = server.Serve(listener)
}

func (p *Proxy) request(w http.ResponseWriter, r *http.Request, host string, addr netip.AddrPort) {
	if (r.Host != host && r.Host != host+":443") || !strings.HasPrefix(r.RequestURI, "/") ||
		r.Method == http.MethodConnect || r.Header.Get("Upgrade") != "" || len(r.Trailer) != 0 ||
		!p.approved(host) || !p.granted(host, addr.Addr()) {
		w.WriteHeader(http.StatusForbidden)
		return
	}

	// Verify a fresh upstream connection before invoking the provider, even
	// when the guest reuses its connection. Never resolve the host again.
	ctx, cancel := context.WithTimeout(r.Context(), handshakeTimeout)
	defer cancel()

	raw, err := p.dial(ctx, "tcp", addr.String())
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer closeConn(raw)

	var config tls.Config

	config.ServerName = host
	config.RootCAs = p.roots
	config.MinVersion = tls.VersionTLS12

	upstream := tls.Client(raw, &config)
	if upstream.HandshakeContext(ctx) != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}

	name, value, err := p.header(r.Context(), host)
	if err != nil || name == "" || value == "" || !p.approved(host) || !p.granted(host, addr.Addr()) {
		w.WriteHeader(http.StatusBadGateway)
		return
	}

	var transport http.Transport

	transport.DisableKeepAlives = true
	transport.DisableCompression = true
	transport.ResponseHeaderTimeout = time.Minute
	transport.DialTLSContext = func(context.Context, string, string) (net.Conn, error) {
		return upstream, nil
	}

	var proxy httputil.ReverseProxy

	proxy.ErrorLog = log.New(io.Discard, "", 0)
	proxy.Transport = &transport
	proxy.Rewrite = func(req *httputil.ProxyRequest) {
		req.Out.URL.Scheme = "https"
		req.Out.URL.Host = host
		req.Out.Host = host
		req.Out.Header.Set(name, value)
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.StatusCode == http.StatusSwitchingProtocols {
			return errors.New("protocol switch denied")
		}

		return nil
	}
	proxy.ServeHTTP(w, r)
}
