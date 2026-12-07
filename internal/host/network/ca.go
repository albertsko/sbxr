package network

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"
)

type authority struct {
	root   *x509.Certificate
	key    *ecdsa.PrivateKey
	mu     sync.Mutex
	leaves map[string]*tls.Certificate
}

func newAuthority(now time.Time) (*authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate root key: %w", err)
	}

	serial, err := certificateSerial()
	if err != nil {
		return nil, err
	}

	template := &x509.Certificate{ //nolint:exhaustruct_v5 // Only CA certificate fields are needed.
		SerialNumber: serial,
		Subject: pkix.Name{ //nolint:exhaustruct_v5 // Only the common name is needed.
			CommonName: "sbxr boot CA",
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("create root certificate: %w", err)
	}

	root, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse root certificate: %w", err)
	}

	return &authority{root: root, key: key, mu: sync.Mutex{}, leaves: make(map[string]*tls.Certificate)}, nil
}

// certificate must only be called for hosts in the interceptor's immutable rule map.
func (a *authority) certificate(host string, now time.Time) (*tls.Certificate, error) {
	if !certificateHost(host) {
		return nil, errors.New("invalid certificate DNS name")
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if now.Before(a.root.NotBefore) || !now.Before(a.root.NotAfter) {
		return nil, errors.New("boot CA is not valid at requested time")
	}

	if cached := a.leaves[host]; cached != nil && !now.Before(cached.Leaf.NotBefore) &&
		now.Before(cached.Leaf.NotAfter) {
		return cached, nil
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate leaf key: %w", err)
	}

	serial, err := certificateSerial()
	if err != nil {
		return nil, err
	}

	// Backdate for guest clock skew without extending the 24-hour validity window.
	start := now.Add(-5 * time.Minute)
	if start.Before(a.root.NotBefore) {
		start = a.root.NotBefore
	}

	expiry := start.Add(24 * time.Hour)
	if expiry.After(a.root.NotAfter) {
		expiry = a.root.NotAfter
	}

	template := &x509.Certificate{ //nolint:exhaustruct_v5 // Only server leaf certificate fields are needed.
		SerialNumber: serial, NotBefore: start, NotAfter: expiry, DNSNames: []string{host},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, a.root, &key.PublicKey, a.key)
	if err != nil {
		return nil, fmt.Errorf("create leaf certificate: %w", err)
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse leaf certificate: %w", err)
	}

	cert := &tls.Certificate{ //nolint:exhaustruct_v5 // No stapled OCSP or SCTs.
		Certificate: [][]byte{der},
		PrivateKey:  key,
		Leaf:        leaf,
	}
	a.leaves[host] = cert

	return cert, nil
}

func (a *authority) publicPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: a.root.Raw})
}

func certificateSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)

	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial: %w", err)
	}

	return serial.Add(serial, big.NewInt(1)), nil
}

func certificateHost(host string) bool {
	if host == "" || len(host) > 253 || net.ParseIP(host) != nil {
		return false
	}

	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}

		for _, char := range label {
			letter := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'

			digit := char >= '0' && char <= '9'
			if !letter && !digit && char != '-' {
				return false
			}
		}
	}

	return true
}
