package intercept

import (
	"container/list"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"golang.org/x/net/http/httpguts"
)

const maxRenderedValueBytes = 16 << 10

type transportKey struct {
	hostID           string
	name             string
	destination      string
	policyGeneration uint64
	ruleGeneration   uint64
	caGeneration     uint64
}

type transportEntry struct {
	transport *http.Transport
	element   *list.Element
}

func (p *Proxy) forward(w http.ResponseWriter, req *http.Request, flow Flow, protocol string, abort func() error) {
	managed, err := p.opts.Resolve(req.Context(), flow.SNI, flow.RuleGeneration)
	if err != nil {
		p.event(flow, protocol, "deny", "source_failure")
		writeForbidden(w)

		return
	}

	if len(managed) == 0 || validateManagedHeaders(managed) != nil {
		p.event(flow, protocol, "deny", "source_failure")
		writeForbidden(w)

		return
	}

	transport, err := p.transport(flow)
	if err != nil {
		p.event(flow, protocol, "deny", "upstream_tls")
		writeBadGateway(w)

		return
	}

	forwardCtx, release, err := p.opts.BeginForward(req.Context(), flow)
	if err != nil || forwardCtx == nil || release == nil {
		p.event(flow, protocol, "deny", "stale_generation")
		writeForbidden(w)

		return
	}
	defer release()

	upstream := upstreamRequest(forwardCtx, req, flow.SNI, managed)
	p.event(flow, protocol, "allow", "forward")

	response, err := transport.RoundTrip(upstream)
	if err != nil {
		if forwardCtx.Err() != nil {
			p.event(flow, protocol, "deny", "revoked")
		} else {
			p.event(flow, protocol, "deny", "upstream_failure")
		}

		writeBadGateway(w)

		return
	}
	defer func() {
		_ = response.Body.Close()
	}()

	stripHopByHop(response.Header)
	copyHeader(w.Header(), response.Header)
	w.WriteHeader(response.StatusCode)

	if _, err := io.Copy(w, response.Body); err != nil {
		_ = abort()
	}
}

func (p *Proxy) transport(flow Flow) (*http.Transport, error) {
	key := transportKey{
		hostID:           flow.HostID,
		name:             strings.ToLower(flow.SNI),
		destination:      flow.Destination.String(),
		policyGeneration: flow.PolicyGeneration,
		ruleGeneration:   flow.RuleGeneration,
		caGeneration:     flow.CAGeneration,
	}

	p.mu.Lock()
	if entry := p.transports[key]; entry != nil {
		p.transportLRU.MoveToFront(entry.element)
		transport := entry.transport
		p.mu.Unlock()

		return transport, nil
	}
	p.mu.Unlock()

	config, err := p.opts.UpstreamTLS(flow.SNI)
	if err != nil {
		return nil, err
	}

	config, err = secureUpstreamTLS(config, flow.SNI)
	if err != nil {
		return nil, err
	}

	//nolint:exhaustruct_v5 // Unset transport hooks deliberately disable ambient behavior.
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           p.numericDialer(flow.Destination),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          p.opts.MaxConnections,
		MaxIdleConnsPerHost:   p.opts.MaxConnections,
		MaxConnsPerHost:       p.opts.MaxConnections,
		TLSClientConfig:       config,
		TLSHandshakeTimeout:   p.opts.HandshakeTimeout,
		ResponseHeaderTimeout: p.opts.HeaderTimeout,
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return nil, errClosed
	}

	if existing := p.transports[key]; existing != nil {
		transport.CloseIdleConnections()
		return existing.transport, nil
	}

	element := p.transportLRU.PushFront(key)

	p.transports[key] = &transportEntry{transport: transport, element: element}
	for len(p.transports) > p.opts.MaxConnections {
		oldest := p.transportLRU.Back()

		oldKey, ok := oldest.Value.(transportKey)
		if !ok {
			return nil, errors.New("invalid transport cache entry")
		}

		old := p.transports[oldKey]
		delete(p.transports, oldKey)
		p.transportLRU.Remove(oldest)
		old.transport.CloseIdleConnections()
	}

	return transport, nil
}

func (p *Proxy) numericDialer(destination netip.AddrPort) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := p.opts.Dial(ctx, destination)
		if err != nil {
			return nil, err
		}

		if err := ctx.Err(); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("numeric dial context: %w", err)
		}

		return conn, nil
	}
}

func secureUpstreamTLS(config *tls.Config, name string) (*tls.Config, error) {
	if config == nil || config.RootCAs == nil || config.InsecureSkipVerify {
		return nil, errUpstreamTLSConfig
	}

	if config.ServerName != "" && !strings.EqualFold(config.ServerName, name) {
		return nil, errUpstreamTLSConfig
	}

	cloned := config.Clone()

	cloned.ServerName = name
	if cloned.MinVersion == 0 || cloned.MinVersion < tls.VersionTLS12 {
		cloned.MinVersion = tls.VersionTLS12
	}

	cloned.NextProtos = nil

	return cloned, nil
}

func upstreamRequest(ctx context.Context, req *http.Request, name string, managed map[string]string) *http.Request {
	upstream := req.Clone(ctx)
	upstream.URL.Scheme = "https"
	upstream.URL.Host = name
	upstream.Host = name
	upstream.RequestURI = ""
	upstream.Close = false
	upstream.Trailer = nil
	upstream.TransferEncoding = nil

	if req.ContentLength == 0 {
		upstream.Body = http.NoBody
	}

	stripHopByHop(upstream.Header)

	for header, value := range managed {
		deleteHeaderFold(upstream.Header, header)
		upstream.Header.Set(header, value)
	}

	return upstream
}

func validateManagedHeaders(managed map[string]string) error {
	seen := make(map[string]struct{}, len(managed))

	for name, value := range managed {
		if !httpguts.ValidHeaderFieldName(name) ||
			!httpguts.ValidHeaderFieldValue(value) ||
			len(value) > maxRenderedValueBytes ||
			strings.EqualFold(name, "Host") ||
			strings.EqualFold(name, "Content-Length") ||
			isHopByHop(name) {
			return errHeader
		}

		folded := strings.ToLower(name)
		if _, exists := seen[folded]; exists {
			return errHeader
		}

		seen[folded] = struct{}{}
	}

	return nil
}

func stripHopByHop(header http.Header) {
	connection := valuesFold(header, "Connection")
	for _, value := range connection {
		for token := range strings.SplitSeq(value, ",") {
			deleteHeaderFold(header, strings.TrimSpace(token))
		}
	}

	for _, name := range []string{
		"Connection",
		"Proxy-Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"TE",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
	} {
		deleteHeaderFold(header, name)
	}
}

func isHopByHop(name string) bool {
	for _, hop := range []string{
		"Connection",
		"Proxy-Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"TE",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
	} {
		if strings.EqualFold(name, hop) {
			return true
		}
	}

	return false
}

func deleteHeaderFold(header http.Header, target string) {
	for name := range header {
		if strings.EqualFold(name, target) {
			delete(header, name)
		}
	}
}

func valuesFold(header http.Header, target string) []string {
	var values []string

	for name, current := range header {
		if strings.EqualFold(name, target) {
			values = append(values, current...)
		}
	}

	return values
}

func copyHeader(destination, source http.Header) {
	maps.Copy(destination, source)
}
