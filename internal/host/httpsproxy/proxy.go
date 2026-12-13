// Package httpsproxy injects boot-scoped credentials into approved HTTPS requests.
package httpsproxy

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"time"
)

const handshakeTimeout = 15 * time.Second

// Proxy belongs to one VM boot.
type Proxy struct {
	ca       *x509.Certificate
	key      *ecdsa.PrivateKey
	granted  func(string, netip.Addr) bool
	approved func(string) bool
	header   func(context.Context, string) (string, string, error)
	roots    *x509.CertPool
	dial     func(context.Context, string, string) (net.Conn, error)
}

// New creates a private signing key and a fresh trust anchor.
func New(granted func(string, netip.Addr) bool, approved func(string) bool,
	header func(context.Context, string) (string, string, error),
) (*Proxy, error) {
	if granted == nil || approved == nil || header == nil {
		return nil, errors.New("missing HTTPS credential policy")
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate boot key: %w", err)
	}

	now := time.Now()

	var template x509.Certificate

	template.Subject.CommonName = "sbxr boot CA"
	template.NotBefore = now.Add(-time.Minute)
	template.NotAfter = now.AddDate(10, 0, 0)
	template.IsCA = true
	template.BasicConstraintsValid = true
	template.MaxPathLenZero = true
	template.KeyUsage = x509.KeyUsageCertSign

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("sign boot CA: %w", err)
	}

	ca, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse boot CA: %w", err)
	}

	var dialer net.Dialer

	dialer.Timeout = handshakeTimeout

	return &Proxy{ca: ca, key: key, granted: granted, approved: approved, header: header, roots: nil, dial: dialer.DialContext}, nil
}

// CA returns only the public boot certificate in PEM format.
func (p *Proxy) CA() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: p.ca.Raw})
}

func (p *Proxy) config(host string) (*tls.Config, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate server key: %w", err)
	}

	now := time.Now()

	var leaf x509.Certificate

	leaf.DNSNames = []string{host}
	leaf.NotBefore = now.Add(-time.Minute)
	leaf.NotAfter = now.Add(24 * time.Hour)
	leaf.KeyUsage = x509.KeyUsageDigitalSignature
	leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}

	der, err := x509.CreateCertificate(rand.Reader, &leaf, p.ca, &key.PublicKey, p.key)
	if err != nil {
		return nil, fmt.Errorf("sign server certificate: %w", err)
	}

	var cert tls.Certificate

	cert.Certificate = [][]byte{der}
	cert.PrivateKey = key

	var config tls.Config

	config.MinVersion = tls.VersionTLS12
	config.Certificates = []tls.Certificate{cert}
	config.NextProtos = []string{"http/1.1"}
	config.SessionTicketsDisabled = true

	return &config, nil
}

// HTTPS handles one guest connection to an already authorized TCP destination.
func (p *Proxy) HTTPS(ctx context.Context, conn net.Conn, addr netip.AddrPort) {
	defer closeConn(conn)

	stop := context.AfterFunc(ctx, func() { closeConn(conn) })
	defer stop()

	if addr.Port() != 443 || conn.SetDeadline(time.Now().Add(handshakeTimeout)) != nil {
		return
	}

	probe := &helloConn{Conn: conn, prefix: new(bytes.Buffer), forward: false}

	var config tls.Config

	config.MinVersion = tls.VersionTLS12
	config.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		host := hello.ServerName
		if host == "" || !p.approved(host) {
			probe.forward = true
			return nil, errors.New("pass through TLS")
		}

		probe.prefix = nil

		if !p.granted(host, addr.Addr()) {
			return nil, errors.New("no DNS grant")
		}

		return p.config(host)
	}
	server := tls.Server(probe, &config)
	err := server.HandshakeContext(ctx)

	if conn.SetDeadline(time.Time{}) != nil {
		return
	}

	if probe.forward {
		p.tunnel(ctx, conn, addr, probe.prefix)
		return
	}

	if err == nil {
		p.serve(ctx, server, addr)
	}
}

// Save exactly what TLS consumed, including any read-ahead. Suppress the
// local handshake alert when the original TLS stream goes to the destination.
type helloConn struct {
	net.Conn
	prefix  *bytes.Buffer
	forward bool
}

func (c *helloConn) Read(b []byte) (int, error) {
	if c.prefix == nil {
		return c.Conn.Read(b) //nolint:wrapcheck // Preserve net.Conn errors for TLS.
	}

	return io.TeeReader(c.Conn, c.prefix).Read(b) //nolint:wrapcheck // Preserve EOF for TLS.
}

func (c *helloConn) Write(b []byte) (int, error) {
	if c.forward {
		return len(b), nil
	}

	return c.Conn.Write(b) //nolint:wrapcheck // Preserve net.Conn errors for TLS.
}

func closeConn(c net.Conn) { _ = c.Close() }

func (p *Proxy) tunnel(ctx context.Context, client net.Conn, addr netip.AddrPort, prefix io.Reader) {
	upstream, err := p.dial(ctx, "tcp", addr.String())
	if err != nil {
		return
	}
	defer closeConn(upstream)

	stop := context.AfterFunc(ctx, func() { closeConn(upstream) })
	defer stop()

	done := make(chan struct{})
	go func() {
		defer close(done)

		_, err := io.Copy(upstream, io.MultiReader(prefix, client))
		if tcp, ok := upstream.(*net.TCPConn); ok && err == nil {
			_ = tcp.CloseWrite()
			return
		}

		closeConn(upstream)
	}()

	_, _ = io.Copy(client, upstream)
	closeConn(client)
	closeConn(upstream)
	<-done
}
