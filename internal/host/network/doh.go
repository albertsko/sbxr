package network

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/miekg/dns"
)

func newDoHClient() *http.Client {
	dialer := &net.Dialer{}
	dialer.Timeout = time.Second

	return newDoHClientWithDialer(dialer.DialContext)
}

func newDoHClientWithDialer(dial func(context.Context, string, string) (net.Conn, error)) *http.Client {
	transport := &http.Transport{}
	transport.TLSClientConfig = &tls.Config{}
	transport.TLSClientConfig.MinVersion = tls.VersionTLS12
	transport.ForceAttemptHTTP2 = true
	transport.IdleConnTimeout = 90 * time.Second
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialDoH(ctx, network, dial)
	}
	client := &http.Client{}
	client.Transport = transport
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return client
}

func exchangeDoH(ctx context.Context, client *http.Client, q *dns.Msg) (*dns.Msg, error) {
	if q == nil {
		return nil, fmt.Errorf("missing DNS query")
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	wire, err := q.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack DNS query: %w", err)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		"https://security.cloudflare-dns.com/dns-query",
		bytes.NewReader(wire),
	)
	if err != nil {
		return nil, fmt.Errorf("create DoH request: %w", err)
	}

	req.Header.Set("Accept", "application/dns-message")
	req.Header.Set("Content-Type", "application/dns-message")

	response, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("exchange DoH: %w", err)
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DoH status: %s", response.Status)
	}

	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/dns-message" {
		return nil, fmt.Errorf("invalid DoH content type %q", response.Header.Get("Content-Type"))
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, 65536))

	if ctx.Err() != nil {
		return nil, fmt.Errorf("read DoH response: %w", ctx.Err())
	}

	if err != nil {
		return nil, fmt.Errorf("read DoH response: %w", err)
	}

	if len(body) > 65535 {
		return nil, fmt.Errorf("DoH response exceeds 65535 bytes")
	}

	if err := validateDNSWire(body); err != nil {
		return nil, err
	}

	answer := new(dns.Msg)
	if err := answer.Unpack(body); err != nil {
		return nil, fmt.Errorf("unpack DoH response: %w", err)
	}

	if err := validateReply(q, answer); err != nil {
		return nil, err
	}

	return answer, nil
}

func validateReply(q, answer *dns.Msg) error {
	if q == nil || answer == nil {
		return fmt.Errorf("missing DNS query or reply")
	}

	if answer.Id != q.Id || !answer.Response || answer.Opcode != q.Opcode {
		return fmt.Errorf("DNS reply header does not match query")
	}

	if len(q.Question) == 0 || len(answer.Question) != len(q.Question) {
		return fmt.Errorf("DNS reply question count does not match query")
	}

	for i, question := range q.Question {
		got := answer.Question[i]
		if !strings.EqualFold(question.Name, got.Name) || question.Qtype != got.Qtype || question.Qclass != got.Qclass {
			return fmt.Errorf("DNS reply question does not match query")
		}
	}

	return nil
}

func dialDoH(
	ctx context.Context,
	network string,
	dial func(context.Context, string, string) (net.Conn, error),
) (net.Conn, error) {
	var lastErr error

	for _, address := range []string{
		"1.1.1.2:443", "1.0.0.2:443", "[2606:4700:4700::1112]:443", "[2606:4700:4700::1002]:443",
	} {
		conn, err := dial(ctx, network, address)
		if err == nil {
			return conn, nil
		}

		lastErr = err

		if ctx.Err() != nil {
			break
		}
	}

	return nil, fmt.Errorf("dial DoH bootstrap: %w", lastErr)
}

// validateDNSWire checks the final offset that dns.Msg.Unpack does not enforce.
func validateDNSWire(wire []byte) error {
	if len(wire) < 12 {
		return fmt.Errorf("short DNS header")
	}

	offset := 12
	for range int(binary.BigEndian.Uint16(wire[4:6])) {
		_, next, err := dns.UnpackDomainName(wire, offset)
		if err != nil {
			return fmt.Errorf("unpack DNS question name: %w", err)
		}

		offset = next + 4
		if offset > len(wire) {
			return fmt.Errorf("short DNS question")
		}
	}

	answers := int(binary.BigEndian.Uint16(wire[6:8]))
	authorities := int(binary.BigEndian.Uint16(wire[8:10]))
	additionals := int(binary.BigEndian.Uint16(wire[10:12]))

	for range answers + authorities + additionals {
		record, next, err := dns.UnpackRR(wire, offset)
		if err != nil {
			return fmt.Errorf("unpack DNS record: %w", err)
		}

		header := record.Header()
		if (header.Rrtype == dns.TypeA && header.Rdlength != net.IPv4len) ||
			(header.Rrtype == dns.TypeAAAA && header.Rdlength != net.IPv6len) {
			return fmt.Errorf("invalid DNS address record length %d", header.Rdlength)
		}

		offset = next
	}

	if offset != len(wire) {
		return fmt.Errorf("trailing DNS reply data")
	}

	return nil
}
