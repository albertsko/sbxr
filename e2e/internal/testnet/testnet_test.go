package testnet

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/testclient"
)

func TestNetworkStartsAndEveryServiceAnswers(t *testing.T) {
	t.Parallel()

	hostIP, err := PhysicalHostIP(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	network, err := StartSuite(t.Context(), hostIP)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer closeCancel()

		if err := network.Close(closeCtx); err != nil {
			t.Errorf("close test network: %v", err)
		}
	})

	for name, address := range map[string]string{
		"http":  network.Addresses.HTTP,
		"https": network.Addresses.HTTPS,
		"dns":   network.Addresses.DNS,
		"doh":   network.Addresses.DoH,
		"dot":   network.Addresses.DoT,
		"quic":  network.Addresses.QUIC,
	} {
		if address == "" {
			t.Errorf("%s address is empty", name)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	network.ClearHTTPSRequests()

	result, err := testclient.Run(
		ctx,
		clientOptions(
			testclient.ModeHTTPS,
			network.Addresses.HTTPS,
			strings.TrimSuffix(HTTPSName, "."),
			strings.TrimSuffix(HTTPSName, "."),
			network.CAPEM,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	if result.Status != 200 {
		t.Fatalf("HTTPS status = %d, want 200", result.Status)
	}

	if err := network.WaitForHTTPSRequest(ctx); err != nil {
		t.Fatal(err)
	}

	if err := network.WaitForHTTPSClose(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPhysicalIPListenerRejectsOtherLocalAddresses(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	hostIP, err := PhysicalHostIP(ctx)
	if err != nil {
		t.Fatal(err)
	}

	underlying, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}

	listener, err := newPhysicalIPListener(underlying, net.ParseIP(hostIP))
	if err != nil {
		_ = underlying.Close()

		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})

	listenerAddress, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("restricted listener address type = %T, want *net.TCPAddr", listener.Addr())
	}

	if !listenerAddress.IP.Equal(net.ParseIP(hostIP)) {
		t.Fatalf("restricted listener address = %s, want host IP %s", listenerAddress, hostIP)
	}

	type acceptResult struct {
		connection net.Conn
		err        error
	}

	accepted := make(chan acceptResult, 1)

	go func() {
		connection, err := listener.Accept()
		accepted <- acceptResult{connection: connection, err: err}
	}()

	dialer := net.Dialer{}

	rejected, err := dialer.DialContext(
		ctx,
		"tcp4",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(listenerAddress.Port)),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := rejected.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		_ = rejected.Close()

		t.Fatal(err)
	}

	var payload [1]byte

	_, readErr := rejected.Read(payload[:])
	_ = rejected.Close()

	if readErr == nil {
		t.Fatal("connection to a non-physical local address remained open")
	}

	if timeoutErr, ok := errors.AsType[net.Error](readErr); ok && timeoutErr.Timeout() {
		t.Fatal("connection to a non-physical local address was not closed")
	}

	allowed, err := dialer.DialContext(
		ctx,
		"tcp4",
		net.JoinHostPort(hostIP, strconv.Itoa(listenerAddress.Port)),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = allowed.Close() }()

	select {
	case result := <-accepted:
		if result.err != nil {
			t.Fatal(result.err)
		}
		defer func() { _ = result.connection.Close() }()

		localAddress, ok := result.connection.LocalAddr().(*net.TCPAddr)
		if !ok || !localAddress.IP.Equal(net.ParseIP(hostIP)) {
			t.Fatalf("accepted local address = %v, want host IP %s", result.connection.LocalAddr(), hostIP)
		}
	case <-ctx.Done():
		t.Fatalf("accept physical-host connection: %v", ctx.Err())
	}
}

func TestGeneratedCertificateIdentifiesItsAuthority(t *testing.T) {
	t.Parallel()

	certificate, caPEM, err := generateCertificate(net.ParseIP("192.0.2.1"))
	if err != nil {
		t.Fatal(err)
	}

	block, rest := pem.Decode(caPEM)
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatal("test CA is not one PEM certificate")
	}

	caCertificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}

	if len(certificate.Certificate) != 1 {
		t.Fatalf("server certificate chain length = %d, want 1", len(certificate.Certificate))
	}

	serverCertificate, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}

	if len(caCertificate.SubjectKeyId) == 0 {
		t.Fatal("test CA has no subject key identifier")
	}

	if !bytes.Equal(serverCertificate.AuthorityKeyId, caCertificate.SubjectKeyId) {
		t.Fatal("server authority key identifier does not match the test CA")
	}
}

func TestContendedHTTPSLeaseHonorsDeadline(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "https.lock")

	owner, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()

	if err := reserveHTTPS(t.Context(), owner); err != nil {
		t.Fatal(err)
	}

	waiter, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	if err := reserveHTTPS(ctx, waiter); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended lease: got %v, want deadline exceeded", err)
	}
}
