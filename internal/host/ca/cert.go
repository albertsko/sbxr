package ca

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"net/netip"
	"strings"
	"time"
)

const (
	rootLifetime = 20 * 365 * 24 * time.Hour
	leafLifetime = time.Hour
)

func generateRoot(
	hostID string,
	store string,
	generation uint64,
) ([]byte, Public, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, Public{}, errors.New("generate CA private key")
	}

	now := time.Now()

	serial, err := randomSerial()
	if err != nil {
		return nil, Public{}, err
	}

	//nolint:exhaustruct_v5 // Certificate templates intentionally set only issuance fields.
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{ //nolint:exhaustruct_v5 // The root subject needs only a common name.
			CommonName: "sbxr host VM " + hostID,
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(rootLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}

	certificateDER, err := x509.CreateCertificate(
		rand.Reader,
		template,
		template,
		&key.PublicKey,
		key,
	)
	if err != nil {
		return nil, Public{}, errors.New("create CA certificate")
	}

	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, Public{}, errors.New("encode CA private key")
	}

	certificatePEM := pem.EncodeToMemory(&pem.Block{
		Type:    "CERTIFICATE",
		Headers: nil,
		Bytes:   certificateDER,
	})
	sum := sha256.Sum256(certificateDER)

	return keyDER, Public{
		HostID:      hostID,
		Store:       store,
		Fingerprint: strings.ToUpper(hex.EncodeToString(sum[:])),
		Generation:  generation,
		PEM:         certificatePEM,
	}, nil
}

func verifyKeyPublic(keyDER []byte, certificatePEM []byte) error {
	key, err := parsePrivateKey(keyDER)
	if err != nil {
		return err
	}

	certificate, err := parseCertificate(certificatePEM)
	if err != nil {
		return err
	}

	public, ok := certificate.PublicKey.(*ecdsa.PublicKey)
	if !ok ||
		public.Curve != elliptic.P256() ||
		key.Curve != elliptic.P256() ||
		!public.Equal(key.Public()) {
		return errors.New("CA private key does not match the public certificate")
	}

	if !certificate.IsCA || !certificate.BasicConstraintsValid {
		return errors.New("CA public certificate is not a CA")
	}

	if len(certificate.PermittedDNSDomains) != 0 ||
		len(certificate.ExcludedDNSDomains) != 0 {
		return errors.New("CA public certificate unexpectedly has name constraints")
	}

	return nil
}

func issueLeaf(
	domain string,
	certificatePEM []byte,
	keyDER []byte,
) (tls.Certificate, error) {
	caKey, err := parsePrivateKey(keyDER)
	if err != nil {
		return tls.Certificate{}, err
	}

	caCertificate, err := parseCertificate(certificatePEM)
	if err != nil {
		return tls.Certificate{}, err
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, errors.New("generate leaf private key")
	}

	serial, err := randomSerial()
	if err != nil {
		return tls.Certificate{}, err
	}

	now := time.Now()

	notAfter := now.Add(leafLifetime)
	if caCertificate.NotAfter.Before(notAfter) {
		notAfter = caCertificate.NotAfter
	}

	if !notAfter.After(now) {
		return tls.Certificate{}, errors.New("CA certificate is expired")
	}

	//nolint:exhaustruct_v5 // Certificate templates intentionally set only issuance fields.
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{ //nolint:exhaustruct_v5 // The leaf subject needs only a common name.
			CommonName: domain,
		},
		DNSNames:    []string{domain},
		NotBefore:   now.Add(-time.Minute),
		NotAfter:    notAfter,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	leafDER, err := x509.CreateCertificate(
		rand.Reader,
		template,
		caCertificate,
		&leafKey.PublicKey,
		caKey,
	)
	if err != nil {
		return tls.Certificate{}, errors.New("create leaf certificate")
	}

	return tls.Certificate{
		Certificate:                  [][]byte{leafDER},
		PrivateKey:                   leafKey,
		SupportedSignatureAlgorithms: nil,
		OCSPStaple:                   nil,
		SignedCertificateTimestamps:  nil,
		Leaf:                         nil,
	}, nil
}

func parsePrivateKey(data []byte) (*ecdsa.PrivateKey, error) {
	value, err := x509.ParsePKCS8PrivateKey(data)
	if err != nil {
		return nil, errors.New("parse CA private key")
	}

	key, ok := value.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("CA private key is not ECDSA P-256")
	}

	return key, nil
}

func parseCertificate(data []byte) (*x509.Certificate, error) {
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("parse CA public certificate PEM")
	}

	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errors.New("parse CA public certificate")
	}

	return certificate, nil
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)

	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, errors.New("generate certificate serial")
	}

	if serial.Sign() == 0 {
		serial.SetInt64(1)
	}

	return serial, nil
}

func validateDomain(domain string) error {
	if domain == "" || len(domain) > 253 || domain != strings.ToLower(domain) {
		return errors.New("leaf domain is not a canonical ASCII DNS name")
	}

	if _, err := netip.ParseAddr(domain); err == nil || strings.HasSuffix(domain, ".") {
		return errors.New("leaf domain is not a canonical ASCII DNS name")
	}

	for _, character := range domain {
		if character > 0x7f {
			return errors.New("leaf domain is not a canonical ASCII DNS name")
		}
	}

	labels := strings.SplitSeq(domain, ".")
	for label := range labels {
		if label == "" ||
			len(label) > 63 ||
			label[0] == '-' ||
			label[len(label)-1] == '-' {
			return errors.New("leaf domain is not a canonical ASCII DNS name")
		}

		for _, character := range label {
			if character >= 'a' && character <= 'z' ||
				character >= '0' && character <= '9' ||
				character == '-' {
				continue
			}

			return errors.New("leaf domain is not a canonical ASCII DNS name")
		}
	}

	return nil
}
