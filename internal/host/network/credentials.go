package network

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	trustroots "github.com/albertsko/sbxr/internal/host/roots"
	"github.com/albertsko/sbxr/internal/vm"
)

type interceptor struct {
	authority  *authority
	rules      map[string]vm.Credential
	gate       *gate
	readSecret func(context.Context, string) ([]byte, error)
	roots      *x509.CertPool
	mu         sync.Mutex
	closed     bool
	sessions   map[*credentialSession]context.CancelFunc
	workers    sync.WaitGroup
}

func newInterceptor(
	rules []vm.Credential,
	g *gate,
	readSecret func(context.Context, string) ([]byte, error),
	roots *x509.CertPool,
) (*interceptor, error) {
	// Match Go's HTTP/2 logger, which checks substrings rather than parsing GODEBUG entries.
	debug := os.Getenv("GODEBUG")
	if strings.Contains(debug, "http2debug=1") || strings.Contains(debug, "http2debug=2") {
		return nil, errors.New("credential interception is incompatible with GODEBUG HTTP/2 logging")
	}

	normalized := make(map[string]vm.Credential, len(rules))
	for _, rule := range rules {
		value, err := rule.Normalized()
		if err != nil {
			return nil, errors.New("invalid credential rule")
		}

		if _, exists := normalized[value.Host]; exists {
			return nil, errors.New("duplicate credential host")
		}

		normalized[value.Host] = value
	}

	if roots == nil {
		var err error

		roots, err = credentialTrustRoots(x509.SystemCertPool())
		if err != nil {
			return nil, errors.New("load credential trust roots")
		}
	}

	a, err := newAuthority(time.Now())
	if err != nil {
		return nil, errors.New("create credential authority")
	}

	for host := range normalized {
		g.credentialHosts[host] = true
	}

	return &interceptor{
		mu: sync.Mutex{}, closed: false, workers: sync.WaitGroup{},
		authority:  a,
		rules:      normalized,
		gate:       g,
		readSecret: readSecret,
		roots:      roots.Clone(),
		sessions:   make(map[*credentialSession]context.CancelFunc),
	}, nil
}

func (i *interceptor) selectTLS(guest net.Conn, destination netip.AddrPort) (net.Conn, *vm.Credential, error) {
	if destination.Port() != 443 {
		return guest, nil, nil
	}

	replay, hello, err := peekClientHello(guest)
	if err != nil {
		return replay, nil, errors.New("inspect credential TLS")
	}

	rule, exists := i.rules[hello.host]
	if !hello.valid || !exists || !i.gate.allowsName(hello.host, destination.Addr(), time.Now()) {
		return replay, nil, nil
	}

	return replay, &rule, nil
}

func (i *interceptor) serveHTTP(
	ctx context.Context,
	guest net.Conn,
	destination netip.AddrPort,
	rule vm.Credential,
	dialTimeout time.Duration,
) error {
	transport := credentialTransport(rule.Host, destination, i.roots, credentialDial(i.gate, rule.Host, dialTimeout))
	return i.serveSession(ctx, guest, destination, rule, transport)
}

func (i *interceptor) serveSession(
	ctx context.Context, guest net.Conn, destination netip.AddrPort, rule vm.Credential, transport *http.Transport,
) error {
	defer transport.CloseIdleConnections()
	defer func() { _ = guest.Close() }()

	configured, ok := i.rules[rule.Host]
	if !ok || configured != rule || destination.Port() != 443 {
		return errors.New("invalid credential session")
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	session := &credentialSession{}

	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return errors.New("credential interceptor is closed")
	}

	i.sessions[session] = cancel
	i.workers.Add(1)

	i.mu.Unlock()
	defer func() {
		i.mu.Lock()
		delete(i.sessions, session)
		i.mu.Unlock()
		i.workers.Done()
	}()

	cert, err := i.authority.certificate(rule.Host, time.Now())
	if err != nil {
		return errors.New("create credential certificate")
	}

	listener := &credentialListener{
		conn:     guest,
		done:     make(chan struct{}),
		mu:       sync.Mutex{},
		accepted: false,
		once:     sync.Once{},
	}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second} //nolint:exhaustruct_v5 // Session fields are set below.
	server.TLSConfig = &tls.Config{                            //nolint:exhaustruct_v5 // TLS server fields.
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{*cert},
		NextProtos:   []string{"h2", "http/1.1"},
	}
	server.SetKeepAlivesEnabled(false)
	server.IdleTimeout = 90 * time.Second
	// net/http reserves another 4096 bytes of read-buffer slack.
	server.MaxHeaderBytes = (64 << 10) - 4096
	server.DisableGeneralOptionsHandler = true
	server.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
		"h2": func(_ *http.Server, conn *tls.Conn, handler http.Handler) {
			session.mu.Lock()
			if session.closed {
				session.mu.Unlock()
				return
			}

			session.handlers.Add(1)

			session.mu.Unlock()
			defer session.handlers.Done()

			// Serve HTTP/2 on decrypted TLS bytes so frame boundaries can carry deadlines.
			protocols := new(http.Protocols)
			protocols.SetUnencryptedHTTP2(true)

			base := &http.Server{} //nolint:gosec // Header timeout is set below.
			base.DisableGeneralOptionsHandler = true
			base.Handler = handler
			base.Protocols = protocols
			base.MaxHeaderBytes = (64 << 10) - 320 // HTTP/2 adds 320 bytes of header-list overhead.
			base.ReadHeaderTimeout = 5 * time.Second
			base.IdleTimeout = 90 * time.Second
			base.ErrorLog = server.ErrorLog
			base.BaseContext = func(net.Listener) context.Context { return ctx }
			bounded := &credentialH2Conn{
				Conn:      conn,
				preface:   24,
				header:    [9]byte{},
				offset:    0,
				remaining: 0,
				block:     false,
				endBlock:  false,
			}
			listener := &credentialListener{
				conn:     bounded,
				done:     make(chan struct{}),
				mu:       sync.Mutex{},
				accepted: false,
				once:     sync.Once{},
			}
			_ = base.Serve(listener)
		},
	}
	server.ErrorLog = log.New(io.Discard, "", 0)
	server.BaseContext = func(net.Listener) context.Context { return ctx }
	handler := credentialHandler(rule, i.readSecret, transport)
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session.mu.Lock()
		if session.closed {
			session.mu.Unlock()
			return
		}

		session.handlers.Add(1)

		session.mu.Unlock()
		defer session.handlers.Done()

		handler.ServeHTTP(w, r)
	})
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = server.Close()
		_ = listener.Close()

		close(stopped)
	})
	err = server.ServeTLS(listener, "", "")

	cancel()

	if !stop() {
		<-stopped
	}

	_ = server.Close()
	_ = listener.Close()

	session.mu.Lock()
	session.closed = true
	session.mu.Unlock()
	session.handlers.Wait()

	if err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, http.ErrServerClosed) {
		return errors.New("credential HTTP session failed")
	}

	return nil
}

func (i *interceptor) close() {
	i.mu.Lock()

	i.closed = true
	for _, cancel := range i.sessions {
		cancel()
	}
	i.mu.Unlock()
	i.workers.Wait()
}

type credentialSession struct {
	mu       sync.Mutex
	closed   bool
	handlers sync.WaitGroup
}

func credentialTransport(
	host string,
	destination netip.AddrPort,
	roots *x509.CertPool,
	dial func(context.Context, string, string) (net.Conn, error),
) *http.Transport {
	transport := &http.Transport{}
	transport.TLSClientConfig = &tls.Config{}
	transport.TLSClientConfig.MinVersion = tls.VersionTLS12
	transport.TLSClientConfig.RootCAs = roots
	transport.TLSClientConfig.ServerName = host
	transport.ForceAttemptHTTP2 = true
	transport.DisableKeepAlives = true
	transport.TLSHandshakeTimeout = 5 * time.Second
	transport.MaxResponseHeaderBytes = 64 << 10
	transport.IdleConnTimeout = 90 * time.Second
	transport.DialTLSContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		conn, err := dial(ctx, network, destination.String())
		if err != nil {
			return nil, err
		}

		secure := tls.Client(conn, transport.TLSClientConfig)

		handshake, cancel := context.WithTimeout(ctx, transport.TLSHandshakeTimeout)
		defer cancel()

		if err := secure.HandshakeContext(handshake); err != nil {
			_ = secure.Close()
			return nil, errors.New("credential upstream TLS handshake failed")
		}

		if secure.ConnectionState().NegotiatedProtocol == "h2" {
			return secure, nil
		}

		return &credentialHTTP1Conn{
			Conn:      secure,
			header:    nil,
			line:      0,
			final:     false,
			nominated: atomic.Pointer[[]string]{},
		}, nil
	}

	return transport
}

// The second Accept waits for connection closure so ServeTLS keeps the session alive.
type credentialListener struct {
	conn     net.Conn
	mu       sync.Mutex
	accepted bool
	done     chan struct{}
	once     sync.Once
}

func (l *credentialListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	first := !l.accepted
	l.accepted = true
	l.mu.Unlock()

	if first {
		return &credentialConn{Conn: l.conn, listener: l}, nil
	}

	<-l.done

	return nil, net.ErrClosed
}

func (l *credentialListener) Close() error {
	l.once.Do(func() { _ = l.conn.Close(); close(l.done) })
	return nil
}
func (l *credentialListener) Addr() net.Addr { return l.conn.LocalAddr() }

type credentialConn struct {
	net.Conn
	listener *credentialListener
}

func (c *credentialConn) Close() error { return c.listener.Close() }

func credentialDial(
	g *gate,
	host string,
	timeout time.Duration,
) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		destination, err := netip.ParseAddrPort(address)
		if err != nil || !g.allowsName(host, destination.Addr(), time.Now()) {
			return nil, errors.New("credential name grant unavailable")
		}

		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		return g.DialContext(ctx, network, address)
	}
}

func credentialTrustRoots(pool *x509.CertPool, loadErr error) (*x509.CertPool, error) {
	if loadErr != nil || pool == nil || pool.Equal(x509.NewCertPool()) {
		fallback, err := trustroots.Pool()
		if err != nil {
			return nil, errors.New("load credential trust roots")
		}

		return fallback, nil
	}

	return pool, nil
}
