package intercept

import (
	"container/list"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	defaultHandshakeTimeout = 5 * time.Second
	defaultHeaderTimeout    = 5 * time.Second
	defaultMaxConnections   = 128
	defaultMaxStreams       = 32
)

var (
	errClosed            = errors.New("interceptor is closed")
	errConnectionLimit   = errors.New("intercepted connection limit reached")
	errFlow              = errors.New("invalid intercepted flow")
	errHandshake         = errors.New("downstream TLS handshake failed")
	errLeaf              = errors.New("downstream certificate unavailable")
	errUnsupportedALPN   = errors.New("unsupported downstream protocol")
	errUpstreamTLSConfig = errors.New("invalid upstream TLS configuration")
)

// Flow identifies one admitted intercepted connection and its generations.
type Flow struct {
	HostID           string
	SNI              string
	Destination      netip.AddrPort
	PolicyGeneration uint64
	RuleGeneration   uint64
	CAGeneration     uint64
}

// Event is a secret-free interception decision.
type Event struct {
	HostID           string
	Domain           string
	Credential       string
	Protocol         string
	Verdict          string
	Reason           string
	Destination      netip.AddrPort
	PolicyGeneration uint64
	RuleGeneration   uint64
	CAGeneration     uint64
}

// Options supplies the host-owned boundaries used by [Proxy].
type Options struct {
	Leaf         func(context.Context, string, uint64) (tls.Certificate, error)
	Resolve      func(context.Context, string, uint64) (map[string]string, error)
	Dial         func(context.Context, netip.AddrPort) (net.Conn, error)
	UpstreamTLS  func(string) (*tls.Config, error)
	BeginForward func(context.Context, Flow) (
		context.Context,
		func(),
		error,
	)
	OnEvent func(Event)

	HandshakeTimeout time.Duration
	HeaderTimeout    time.Duration
	MaxHeaderBytes   int
	MaxConnections   int
	MaxStreams       int
}

// Proxy terminates and forwards admitted TLS connections.
type Proxy struct {
	opts Options

	mu           sync.Mutex
	closed       bool
	conns        map[net.Conn]activeConn
	connCounts   map[string]int
	leaves       map[leafKey]*list.Element
	leafLRU      list.List
	transports   map[transportKey]*transportEntry
	transportLRU list.List
}

type activeConn struct {
	cancel context.CancelFunc
	hostID string
}

type leafKey struct {
	hostID     string
	name       string
	generation uint64
}

type leafEntry struct {
	key  leafKey
	cert tls.Certificate
}

// New validates opts and returns an interception proxy.
func New(opts Options) (*Proxy, error) {
	normalized, err := normalizeOptions(opts)
	if err != nil {
		return nil, err
	}

	return &Proxy{
		opts:         normalized,
		mu:           sync.Mutex{},
		closed:       false,
		conns:        make(map[net.Conn]activeConn),
		connCounts:   make(map[string]int),
		leaves:       make(map[leafKey]*list.Element),
		leafLRU:      list.List{},
		transports:   make(map[transportKey]*transportEntry),
		transportLRU: list.List{},
	}, nil
}

// Serve owns conn until the intercepted connection closes.
func (p *Proxy) Serve(ctx context.Context, conn net.Conn, flow Flow) error {
	if conn == nil || flow.HostID == "" || !flow.Destination.IsValid() || flow.Destination.Port() != 443 {
		return errFlow
	}

	if err := validateDNSName(flow.SNI); err != nil {
		return errFlow
	}

	serveCtx, cancel := context.WithCancel(ctx)
	if err := p.addConn(conn, cancel, flow.HostID); err != nil {
		cancel()

		_ = conn.Close()

		return err
	}
	defer func() {
		cancel()
		p.removeConn(conn)
		_ = conn.Close()
	}()

	stopClose := context.AfterFunc(serveCtx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	cert, err := p.leaf(serveCtx, flow)
	if err != nil {
		p.event(flow, "", "deny", "certificate_unavailable")
		return errLeaf
	}

	tlsConn := tls.Server(conn, downstreamTLSConfig(cert, flow.SNI))
	if err := tlsConn.SetDeadline(time.Now().Add(p.opts.HandshakeTimeout)); err != nil {
		return fmt.Errorf("set handshake deadline: %w", err)
	}

	if err := tlsConn.HandshakeContext(serveCtx); err != nil {
		p.event(flow, "", "deny", "tls_handshake")
		return errHandshake
	}

	if err := tlsConn.SetDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clear handshake deadline: %w", err)
	}

	state := tlsConn.ConnectionState()
	if !strings.EqualFold(state.ServerName, flow.SNI) {
		p.event(flow, "", "deny", "sni_mismatch")
		return errHandshake
	}

	switch state.NegotiatedProtocol {
	case "h2":
		return p.serveH2(serveCtx, tlsConn, flow)
	case "", "http/1.1":
		return p.serveH1(serveCtx, tlsConn, flow)
	default:
		p.event(flow, state.NegotiatedProtocol, "deny", "unsupported_protocol")
		return errUnsupportedALPN
	}
}

// Close closes active intercepted connections and idle upstream connections.
func (p *Proxy) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}

	p.closed = true

	conns := make([]net.Conn, 0, len(p.conns))
	for conn, active := range p.conns {
		active.cancel()

		conns = append(conns, conn)
	}

	transports := make([]*http.Transport, 0, len(p.transports))
	for _, entry := range p.transports {
		transports = append(transports, entry.transport)
	}
	p.mu.Unlock()

	var errs []error
	for _, conn := range conns {
		errs = append(errs, conn.Close())
	}

	for _, transport := range transports {
		transport.CloseIdleConnections()
	}

	return errors.Join(errs...)
}

func normalizeOptions(opts Options) (Options, error) {
	if opts.Leaf == nil || opts.Resolve == nil || opts.Dial == nil || opts.UpstreamTLS == nil ||
		opts.BeginForward == nil {
		return Options{}, errors.New("interceptor options require every host boundary")
	}

	if opts.OnEvent == nil {
		opts.OnEvent = func(Event) {}
	}

	var err error

	opts.HandshakeTimeout, err = boundedDuration(opts.HandshakeTimeout, defaultHandshakeTimeout)
	if err != nil {
		return Options{}, fmt.Errorf("handshake timeout: %w", err)
	}

	opts.HeaderTimeout, err = boundedDuration(opts.HeaderTimeout, defaultHeaderTimeout)
	if err != nil {
		return Options{}, fmt.Errorf("header timeout: %w", err)
	}

	opts.MaxHeaderBytes, err = boundedInt(opts.MaxHeaderBytes, maxRequestHeaderBytes)
	if err != nil {
		return Options{}, fmt.Errorf("header bytes: %w", err)
	}

	opts.MaxConnections, err = boundedInt(opts.MaxConnections, defaultMaxConnections)
	if err != nil {
		return Options{}, fmt.Errorf("connections: %w", err)
	}

	opts.MaxStreams, err = boundedInt(opts.MaxStreams, defaultMaxStreams)
	if err != nil {
		return Options{}, fmt.Errorf("streams: %w", err)
	}

	return opts, nil
}

func boundedDuration(value, maximum time.Duration) (time.Duration, error) {
	if value == 0 {
		return maximum, nil
	}

	if value < 0 || value > maximum {
		return 0, errors.New("value exceeds security limit")
	}

	return value, nil
}

func boundedInt(value, maximum int) (int, error) {
	if value == 0 {
		return maximum, nil
	}

	if value < 0 || value > maximum {
		return 0, errors.New("value exceeds security limit")
	}

	return value, nil
}

func downstreamTLSConfig(cert tls.Certificate, sni string) *tls.Config {
	//nolint:exhaustruct_v5 // Unset TLS options retain secure Go defaults.
	return &tls.Config{
		MinVersion:             tls.VersionTLS12,
		NextProtos:             []string{"h2", "http/1.1"},
		SessionTicketsDisabled: true,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if !strings.EqualFold(hello.ServerName, sni) {
				return nil, errHandshake
			}

			return &cert, nil
		},
	}
}

func (p *Proxy) addConn(conn net.Conn, cancel context.CancelFunc, hostID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return errClosed
	}

	if p.connCounts[hostID] >= p.opts.MaxConnections {
		return errConnectionLimit
	}

	p.conns[conn] = activeConn{cancel: cancel, hostID: hostID}
	p.connCounts[hostID]++

	return nil
}

func (p *Proxy) removeConn(conn net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()

	active, exists := p.conns[conn]
	if !exists {
		return
	}

	delete(p.conns, conn)

	p.connCounts[active.hostID]--
	if p.connCounts[active.hostID] == 0 {
		delete(p.connCounts, active.hostID)
	}
}

func (p *Proxy) leaf(ctx context.Context, flow Flow) (tls.Certificate, error) {
	key := leafKey{hostID: flow.HostID, name: strings.ToLower(flow.SNI), generation: flow.CAGeneration}

	p.mu.Lock()
	if element := p.leaves[key]; element != nil {
		p.leafLRU.MoveToFront(element)

		entry, ok := element.Value.(leafEntry)
		if !ok {
			p.mu.Unlock()
			return tls.Certificate{}, errors.New("invalid leaf cache entry")
		}

		cert := entry.cert
		p.mu.Unlock()

		return cert, nil
	}
	p.mu.Unlock()

	cert, err := p.opts.Leaf(ctx, flow.SNI, flow.CAGeneration)
	if err != nil {
		return tls.Certificate{}, err
	}

	if len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return tls.Certificate{}, errors.New("leaf certificate is incomplete")
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return tls.Certificate{}, errClosed
	}

	if element := p.leaves[key]; element != nil {
		p.leafLRU.MoveToFront(element)

		entry, ok := element.Value.(leafEntry)
		if !ok {
			return tls.Certificate{}, errors.New("invalid leaf cache entry")
		}

		return entry.cert, nil
	}

	element := p.leafLRU.PushFront(leafEntry{key: key, cert: cert})

	p.leaves[key] = element
	for len(p.leaves) > p.opts.MaxConnections {
		oldest := p.leafLRU.Back()

		entry, ok := oldest.Value.(leafEntry)
		if !ok {
			return tls.Certificate{}, errors.New("invalid leaf cache entry")
		}

		delete(p.leaves, entry.key)
		p.leafLRU.Remove(oldest)
	}

	return cert, nil
}

func (p *Proxy) event(flow Flow, protocol, verdict, reason string) {
	p.opts.OnEvent(Event{
		HostID:           flow.HostID,
		Domain:           flow.SNI,
		Credential:       "",
		Protocol:         protocol,
		Verdict:          verdict,
		Reason:           reason,
		Destination:      flow.Destination,
		PolicyGeneration: flow.PolicyGeneration,
		RuleGeneration:   flow.RuleGeneration,
		CAGeneration:     flow.CAGeneration,
	})
}
