package network

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestBootAuthority(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	first, err := newAuthority(now)
	if err != nil {
		t.Fatal(err)
	}

	second, err := newAuthority(now)
	if err != nil {
		t.Fatal(err)
	}

	root := authorityRoot(t, first)

	other := authorityRoot(t, second)
	if bytes.Equal(root.Raw, other.Raw) {
		t.Fatal("boots share a root")
	}

	key, ok := root.PublicKey.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		t.Fatal("root is not P-256")
	}

	if !root.IsCA || root.KeyUsage&x509.KeyUsageCertSign == 0 || !root.BasicConstraintsValid {
		t.Fatal("root cannot sign certificates")
	}

	if err := root.CheckSignatureFrom(root); err != nil {
		t.Fatal(err)
	}

	if !root.NotBefore.Equal(now.Add(-5*time.Minute)) || !root.NotAfter.Equal(now.AddDate(10, 0, 0)) {
		t.Fatalf("root lifetime: %v to %v", root.NotBefore, root.NotAfter)
	}

	if len(root.PermittedDNSDomains) != 0 || len(root.ExcludedDNSDomains) != 0 {
		t.Fatal("root has name constraints")
	}

	cert, err := first.certificate(helloTestHost, now)
	if err != nil {
		t.Fatal(err)
	}

	leaf := cert.Leaf
	if leaf == nil {
		t.Fatal("missing parsed leaf")
	}

	if leaf.NotAfter.Sub(leaf.NotBefore) != 24*time.Hour || !leaf.NotBefore.Equal(now.Add(-5*time.Minute)) {
		t.Fatal("wrong leaf lifetime")
	}

	if !slices.Equal(leaf.DNSNames, []string{helloTestHost}) || len(leaf.IPAddresses) != 0 {
		t.Fatal("wrong leaf SANs")
	}

	leafKey, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || leafKey.Curve != elliptic.P256() {
		t.Fatal("leaf is not P-256")
	}

	if leaf.IsCA || !slices.Equal(leaf.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
		t.Fatal("wrong leaf usage")
	}

	if leaf.SerialNumber.Sign() <= 0 {
		t.Fatal("nonpositive serial")
	}

	roots := x509.NewCertPool()
	roots.AddCert(root)

	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: helloTestHost, CurrentTime: now}); err != nil {
		t.Fatal(err)
	}

	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "other.example", CurrentTime: now}); err == nil {
		t.Fatal("verified wrong host")
	}
	// Public material is independently owned and contains no serialized private keys.
	public := first.publicPEM()

	public[0] = 0
	if bytes.Equal(public, first.publicPEM()) {
		t.Fatal("public PEM aliases internal state")
	}
}

func authorityRoot(t *testing.T, a *authority) *x509.Certificate {
	t.Helper()

	block, rest := pem.Decode(a.publicPEM())
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatal("expected only root certificate PEM")
	}

	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}

	return root
}

func TestBootAuthorityReuseAndRenewal(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	a, err := newAuthority(now)
	if err != nil {
		t.Fatal(err)
	}

	first, err := a.certificate(helloTestHost, now)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			cert, certErr := a.certificate(helloTestHost, now.Add(time.Hour))
			if certErr != nil || cert != first {
				t.Errorf("concurrent reuse: %p %v", cert, certErr)
			}
		})
	}

	wg.Wait()

	renewed, err := a.certificate(helloTestHost, now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Equal(first.Certificate[0], renewed.Certificate[0]) ||
		first.Leaf.SerialNumber.Cmp(renewed.Leaf.SerialNumber) == 0 {
		t.Fatal("expired leaf reused")
	}

	different, err := a.certificate("other.example", now)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Equal(first.Certificate[0], different.Certificate[0]) {
		t.Fatal("hosts share leaf")
	}

	root := authorityRoot(t, a)

	capped, err := a.certificate(helloTestHost, root.NotAfter.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	if !capped.Leaf.NotAfter.Equal(root.NotAfter) {
		t.Fatal("leaf outlives root")
	}

	if _, err := a.certificate(helloTestHost, root.NotAfter); err == nil {
		t.Fatal("expired root issued leaf")
	}

	if !bytes.Equal(root.Raw, authorityRoot(t, a).Raw) {
		t.Fatal("root rotated")
	}

	for _, host := range []string{"", publishLoopback4, "*.example", "bad name", "api.example:443"} {
		if _, err := a.certificate(host, now); err == nil {
			t.Errorf("issued leaf for %q", host)
		}
	}
}

func TestBootLeafGuestClockSkew(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	authority, err := newAuthority(now)
	if err != nil {
		t.Fatal(err)
	}

	leaf, err := authority.certificate(helloTestHost, now)
	if err != nil {
		t.Fatal(err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(authority.root)

	for _, behind := range []time.Duration{time.Second, 5 * time.Minute} {
		if _, err := leaf.Leaf.Verify(
			x509.VerifyOptions{Roots: roots, DNSName: helloTestHost, CurrentTime: now.Add(-behind)},
		); err != nil {
			t.Fatalf("guest clock %s behind host must verify freshly issued leaf: %v", behind, err)
		}
	}

	if leaf.Leaf.NotAfter.Sub(leaf.Leaf.NotBefore) != 24*time.Hour {
		t.Fatal("clock skew extended leaf validity beyond 24 hours")
	}
}

func TestBootLeafValidityWithinRoot(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	authority, err := newAuthority(now)
	if err != nil {
		t.Fatal(err)
	}

	leaf, err := authority.certificate(helloTestHost, authority.root.NotBefore.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}

	if leaf.Leaf.NotBefore.Before(authority.root.NotBefore) {
		t.Fatal("leaf validity starts before root validity")
	}

	if leaf.Leaf.NotAfter.Sub(leaf.Leaf.NotBefore) != 24*time.Hour {
		t.Fatal("clamped leaf does not retain 24-hour validity")
	}
}
