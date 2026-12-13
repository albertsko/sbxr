package resolver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/miekg/dns"
)

const (
	security = "security.cloudflare-dns.com"
	secure   = "dns.quad9.net"
	dnsMedia = "application/dns-message"
)

func dohClient() *http.Client {
	// Bootstrap without asking host DNS. Keep the provider name for TLS verification.
	var transport http.Transport

	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		switch address {
		case security + ":443":
			address = "1.1.1.2:443"
		case secure + ":443":
			address = "9.9.9.9:443"
		default:
			return nil, errors.New("unexpected DNS provider")
		}

		conn, err := new(net.Dialer).DialContext(ctx, network, address)
		if err != nil {
			return nil, fmt.Errorf("connect to DNS provider: %w", err)
		}

		return conn, nil
	}
	transport.DisableCompression = true
	transport.IdleConnTimeout = time.Minute

	return &http.Client{
		Transport:     &transport,
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Jar:           nil,
	}
}

func (r *Resolver) doh(ctx context.Context, route string, packet []byte, query *dns.Msg) ([]byte, error) {
	provider := security
	if route == quad9 {
		provider = secure
	}

	resp, err := r.post(ctx, provider, packet)
	if route == auto && ctx.Err() == nil && outage(err) {
		resp, err = r.post(ctx, secure, packet)
	}

	if err != nil {
		return nil, err
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DoH returned HTTP %d", resp.StatusCode)
	}

	if media, _, parseErr := mime.ParseMediaType(resp.Header.Get("Content-Type")); parseErr != nil || media != dnsMedia {
		return nil, errors.New("invalid DoH response content type")
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, dns.MaxMsgSize+1))
	if err != nil {
		return nil, fmt.Errorf("read DoH response: %w", err)
	}

	if len(body) > dns.MaxMsgSize {
		return nil, errors.New("oversized DoH response")
	}

	var reply dns.Msg
	if err := reply.Unpack(body); err != nil {
		return nil, fmt.Errorf("decode DoH response: %w", err)
	}

	if err := validate(query, &reply); err != nil {
		return nil, err
	}

	return body, nil
}

func (r *Resolver) post(ctx context.Context, provider string, packet []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+provider+"/dns-query", bytes.NewReader(packet))
	if err != nil {
		return nil, fmt.Errorf("create DoH request: %w", err)
	}

	req.Header.Set("Accept", dnsMedia)
	req.Header.Set("Content-Type", dnsMedia)

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send DoH request: %w", err)
	}

	return resp, nil
}

// Limit failover to connectivity errors before any HTTP response. In particular,
// TLS validation errors, HTTP refusals and DNS response codes are final.
func outage(err error) bool {
	if err == nil {
		return false
	}

	if e, ok := errors.AsType[net.Error](err); ok && e.Timeout() {
		return true
	}

	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, io.EOF)
}
