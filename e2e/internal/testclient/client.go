// Package testclient implements the network probes used by the e2e client image.
package testclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
	quic "github.com/quic-go/quic-go"
)

const (
	// ModeHTTP sends one plain HTTP request.
	ModeHTTP = "http"
	// ModeHTTPS sends one HTTPS request.
	ModeHTTPS = "https"
	// ModeDoH sends one DNS-over-HTTPS query.
	ModeDoH = "doh"
	// ModeDoT sends one DNS-over-TLS query.
	ModeDoT = "dot"
	// ModeQUIC exchanges one message over a QUIC stream.
	ModeQUIC = "quic"
	// ModeHoldHTTPS keeps one HTTPS connection active until it is reset.
	ModeHoldHTTPS = "hold-https"
	// ModeTCP opens one raw TCP connection.
	ModeTCP = "tcp"
	// ModeVsock connects to a VM socket endpoint.
	ModeVsock = "vsock"

	defaultQueryName = "answer.e2e.sbxr.test."
	quicALPN         = "sbxr-e2e"
)

// This valid ECHConfigList is copied from the Go TLS test corpus. Its public
// name is cloudflare-ech.com, while the inner name comes from Options.Name.
const echConfigHex = "0045fe0d0041590020002092a01233db2218518ccbbbbc24df20686af417b37388de6460e94011974777090004000100010012636c6f7564666c6172652d6563682e636f6d0000"

// Options describes one client operation.
type Options struct {
	Mode    string
	Address string
	Name    string
	Host    string
	CAPEM   []byte
	ECH     bool
	CID     uint32
	Port    uint32
	Payload string
}

// Result is the bounded, non-sensitive result printed by the client command.
type Result struct {
	Status int    `json:"status,omitempty"`
	Body   string `json:"body,omitempty"`
}

// Run executes one client operation.
func Run(ctx context.Context, options Options) (Result, error) {
	switch options.Mode {
	case ModeHTTP:
		return request(ctx, options, false, nil)
	case ModeHTTPS:
		return request(ctx, options, true, nil)
	case ModeDoH:
		return queryDoH(ctx, options)
	case ModeDoT:
		return queryDoT(ctx, options)
	case ModeQUIC:
		return queryQUIC(ctx, options)
	case ModeHoldHTTPS:
		return holdHTTPS(ctx, options)
	case ModeTCP:
		return connectTCP(ctx, options)
	case ModeVsock:
		return Result{}, connectVsock(ctx, options.CID, options.Port)
	default:
		return Result{}, fmt.Errorf("unsupported client mode %q", options.Mode)
	}
}

func connectTCP(ctx context.Context, options Options) (Result, error) {
	dialer := net.Dialer{}

	connection, err := dialer.DialContext(ctx, "tcp", options.Address)
	if err != nil {
		return Result{}, fmt.Errorf("dial %s: %w", options.Address, err)
	}

	if err := connection.Close(); err != nil {
		return Result{}, fmt.Errorf("close %s: %w", options.Address, err)
	}

	return Result{Status: 0, Body: ""}, nil
}

func request(ctx context.Context, options Options, encrypted bool, body []byte) (Result, error) {
	var connection net.Conn

	dialer := net.Dialer{}

	connection, err := dialer.DialContext(ctx, "tcp", options.Address)
	if err != nil {
		return Result{}, fmt.Errorf("dial %s: %w", options.Address, err)
	}
	defer func() {
		_ = connection.Close()
	}()

	if encrypted {
		config, err := tlsConfig(options, nil)
		if err != nil {
			return Result{}, err
		}

		tlsConnection := tls.Client(connection, config)
		if err := tlsConnection.HandshakeContext(ctx); err != nil {
			return Result{}, fmt.Errorf("TLS handshake with %s: %w", options.Address, err)
		}

		connection = tlsConnection
	}

	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}

	url := "http://" + options.Address + "/"
	if encrypted {
		url = "https://" + options.Address + "/"
	}

	request, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return Result{}, fmt.Errorf("create request: %w", err)
	}

	if options.Host != "" {
		request.Host = options.Host
	}

	if options.Mode == ModeDoH {
		request.Header.Set("Accept", "application/dns-message")
		request.Header.Set("Content-Type", "application/dns-message")
	}

	if err := request.Write(connection); err != nil {
		return Result{}, fmt.Errorf("write request: %w", err)
	}

	response, err := http.ReadResponse(bufio.NewReader(connection), request)
	if err != nil {
		return Result{}, fmt.Errorf("read response: %w", err)
	}

	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil {
		_ = response.Body.Close()

		return Result{}, fmt.Errorf("read response body: %w", err)
	}

	if err := response.Body.Close(); err != nil {
		return Result{}, fmt.Errorf("close response body: %w", err)
	}

	if len(responseBody) > 4096 {
		return Result{}, errors.New("response body exceeds 4096 bytes")
	}

	return Result{Status: response.StatusCode, Body: string(responseBody)}, nil
}

func queryDoH(ctx context.Context, options Options) (Result, error) {
	query := new(dns.Msg)
	query.SetQuestion(defaultQueryName, dns.TypeA)

	wire, err := query.Pack()
	if err != nil {
		return Result{}, fmt.Errorf("pack DoH query: %w", err)
	}

	return request(ctx, options, true, wire)
}

func queryDoT(ctx context.Context, options Options) (Result, error) {
	dialer := net.Dialer{}

	rawConnection, err := dialer.DialContext(ctx, "tcp", options.Address)
	if err != nil {
		return Result{}, fmt.Errorf("dial %s: %w", options.Address, err)
	}
	defer func() {
		_ = rawConnection.Close()
	}()

	config, err := tlsConfig(options, nil)
	if err != nil {
		return Result{}, err
	}

	connection := tls.Client(rawConnection, config)
	if err := connection.HandshakeContext(ctx); err != nil {
		return Result{}, fmt.Errorf("TLS handshake with %s: %w", options.Address, err)
	}

	dnsConnection := &dns.Conn{ //nolint:exhaustruct_v5 // The probe needs only the underlying stream.
		Conn: connection,
	}
	query := new(dns.Msg)
	query.SetQuestion(defaultQueryName, dns.TypeA)

	if err := dnsConnection.WriteMsg(query); err != nil {
		return Result{}, fmt.Errorf("write DoT query: %w", err)
	}

	response, err := dnsConnection.ReadMsg()
	if err != nil {
		return Result{}, fmt.Errorf("read DoT response: %w", err)
	}

	return Result{Status: 0, Body: response.String()}, nil
}

func queryQUIC(ctx context.Context, options Options) (Result, error) {
	config, err := tlsConfig(options, []string{quicALPN})
	if err != nil {
		return Result{}, err
	}

	connection, err := quic.DialAddr(ctx, options.Address, config, nil)
	if err != nil {
		return Result{}, fmt.Errorf("dial QUIC %s: %w", options.Address, err)
	}
	defer func() {
		_ = connection.CloseWithError(0, "probe complete")
	}()

	stream, err := connection.OpenStreamSync(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("open QUIC stream: %w", err)
	}

	payload := options.Payload
	if payload == "" {
		payload = "quic-ok"
	}

	if _, err := io.WriteString(stream, payload); err != nil {
		return Result{}, fmt.Errorf("write QUIC stream: %w", err)
	}

	if err := stream.Close(); err != nil {
		return Result{}, fmt.Errorf("finish QUIC stream: %w", err)
	}

	response := make([]byte, len(payload))
	if _, err := io.ReadFull(stream, response); err != nil {
		return Result{}, fmt.Errorf("read QUIC stream: %w", err)
	}

	return Result{Status: 0, Body: string(response)}, nil
}

func holdHTTPS(ctx context.Context, options Options) (Result, error) {
	dialer := net.Dialer{}

	rawConnection, err := dialer.DialContext(ctx, "tcp", options.Address)
	if err != nil {
		return Result{}, fmt.Errorf("dial %s: %w", options.Address, err)
	}
	defer func() {
		_ = rawConnection.Close()
	}()

	config, err := tlsConfig(options, nil)
	if err != nil {
		return Result{}, err
	}

	connection := tls.Client(rawConnection, config)
	if err := connection.HandshakeContext(ctx); err != nil {
		return Result{}, fmt.Errorf("TLS handshake with %s: %w", options.Address, err)
	}

	reader := bufio.NewReader(connection)

	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+options.Address+"/", nil)
		if err != nil {
			return Result{}, fmt.Errorf("create held request: %w", err)
		}

		if options.Host != "" {
			request.Host = options.Host
		}

		if err := request.Write(connection); err != nil {
			return Result{}, fmt.Errorf("write held request: %w", err)
		}

		response, err := http.ReadResponse(reader, request)
		if err != nil {
			return Result{}, fmt.Errorf("read held response: %w", err)
		}

		if _, err := io.Copy(io.Discard, io.LimitReader(response.Body, 4097)); err != nil {
			_ = response.Body.Close()

			return Result{}, fmt.Errorf("read held response body: %w", err)
		}

		if err := response.Body.Close(); err != nil {
			return Result{}, fmt.Errorf("close held response body: %w", err)
		}

		if response.StatusCode != http.StatusOK {
			return Result{}, fmt.Errorf("held request returned %s", response.Status)
		}

		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()

			return Result{}, fmt.Errorf("held connection was not reset: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

func tlsConfig(options Options, protocols []string) (*tls.Config, error) {
	roots := x509.NewCertPool()
	if len(options.CAPEM) != 0 && !roots.AppendCertsFromPEM(options.CAPEM) {
		return nil, errors.New("test client received an invalid test CA")
	}

	config := &tls.Config{ //nolint:exhaustruct_v5 // TLS defaults are intentional except for the test CA and TLS 1.3.
		RootCAs:    roots,
		ServerName: options.Name,
		NextProtos: protocols,
		MinVersion: tls.VersionTLS13,
	}

	if options.Name == "" {
		config.InsecureSkipVerify = true

		verifyConnection, err := verifyNoSNI(options, roots)
		if err != nil {
			return nil, err
		}

		config.VerifyConnection = verifyConnection
	}

	if options.ECH {
		config.EncryptedClientHelloConfigList = mustDecodeECHConfig()
		config.EncryptedClientHelloRejectionVerify = func(tls.ConnectionState) error {
			return nil
		}
	}

	return config, nil
}

func verifyNoSNI(options Options, roots *x509.CertPool) (func(tls.ConnectionState) error, error) {
	host, _, err := net.SplitHostPort(options.Address)
	if err != nil {
		return nil, fmt.Errorf("split TLS address %q: %w", options.Address, err)
	}

	return func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("TLS peer sent no certificate")
		}

		intermediates := x509.NewCertPool()
		for _, certificate := range state.PeerCertificates[1:] {
			intermediates.AddCert(certificate)
		}

		_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{
			DNSName:                   host,
			Intermediates:             intermediates,
			Roots:                     roots,
			CurrentTime:               time.Time{},
			KeyUsages:                 nil,
			MaxConstraintComparisions: 0,
			CertificatePolicies:       nil,
		})
		if err != nil {
			return fmt.Errorf("verify no-SNI certificate for %s: %w", host, err)
		}

		return nil
	}, nil
}

func mustDecodeECHConfig() []byte {
	config, err := hex.DecodeString(echConfigHex)
	if err != nil {
		panic("invalid hard-coded ECH config: " + err.Error())
	}

	return config
}

// ParseUint32 parses a command-line CID or port.
func ParseUint32(value, name string) (uint32, error) {
	parsed, err := strconv.ParseUint(strings.TrimSpace(value), 10, 32)
	if err != nil {
		return 0, fmt.Errorf("parse %s %q: %w", name, value, err)
	}

	return uint32(parsed), nil
}
