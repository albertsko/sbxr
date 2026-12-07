package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func probeHTTPS() error {
	if len(os.Args) != 4 {
		return fmt.Errorf("https requires protocol and trust mode")
	}
	h2 := os.Args[2] == "http2"
	intercepted := os.Args[3] == "intercepted"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Resolve through the ordinary guest resolver before using the granted address.
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", "httpbingo.org")
	if err != nil {
		return err
	}
	if len(ips) == 0 {
		return fmt.Errorf("httpbingo.org has no IPv4 answer")
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(!h2)
	protocols.SetHTTP2(h2)
	transport := &http.Transport{
		Protocols:       protocols,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: "httpbingo.org"},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ips[0].String(), "443"))
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://httpbingo.org/headers", nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("echo service status %d", response.StatusCode)
	}
	var echo struct {
		Headers map[string][]string `json:"headers"`
	}
	if err := json.UnmarshalRead(response.Body, &echo); err != nil {
		return err
	}
	if response.TLS == nil || len(response.TLS.VerifiedChains) == 0 {
		return fmt.Errorf("missing verified public chain")
	}
	result := struct {
		Protocol, Header, Issuer, Root string
		Trust                          bool
	}{
		Protocol: response.Proto,
		Header:   strings.Join(echo.Headers["X-Sbxr-Test-Token"], ","),
		Issuer:   response.TLS.PeerCertificates[0].Issuer.CommonName,
	}
	if intercepted {
		ca, err := inspectGuestTrust()
		if err != nil {
			return err
		}
		if err := response.TLS.PeerCertificates[0].CheckSignatureFrom(ca); err != nil {
			return fmt.Errorf("issuer is not this boot's CA: %w", err)
		}
		chain := response.TLS.VerifiedChains[0]
		if !bytes.Equal(chain[len(chain)-1].Raw, ca.Raw) {
			return fmt.Errorf("verified chain did not terminate at boot CA")
		}
		result.Root = fmt.Sprintf("%x", sha256.Sum256(ca.Raw))
		result.Trust = true
	} else {
		if _, err := os.Stat("/run/sbxr/ca.pem"); !os.IsNotExist(err) {
			return fmt.Errorf("raw guest unexpectedly has CA: %v", err)
		}
		if result.Issuer == "sbxr boot CA" {
			return fmt.Errorf("raw guest received interception certificate")
		}
	}
	return json.MarshalWrite(os.Stdout, result)
}

func inspectGuestTrust() (*x509.Certificate, error) {
	for _, name := range []string{"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "PIP_CERT", "AWS_CA_BUNDLE", "CARGO_HTTP_CAINFO", "DENO_CERT", "NODE_EXTRA_CA_CERTS"} {
		want := "/run/sbxr/ca-bundle.pem"
		if name == "NODE_EXTRA_CA_CERTS" {
			want = "/run/sbxr/ca.pem"
		}
		if os.Getenv(name) != want {
			return nil, fmt.Errorf("incorrect trust environment %s", name)
		}
	}
	for _, name := range []string{"ca.pem", "ca-bundle.pem"} {
		path := "/run/sbxr/" + name
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if info.Mode().Perm() != 0444 {
			return nil, fmt.Errorf("%s mode is %o", name, info.Mode().Perm())
		}
		var fs unix.Statfs_t
		if err := unix.Statfs(path, &fs); err != nil {
			return nil, err
		}
		if fs.Type != 0x01021994 {
			return nil, fmt.Errorf("%s is not on tmpfs", name)
		}
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	readOnly := false
	for line := range strings.SplitSeq(string(mounts), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 6 && fields[4] == "/run/sbxr" && strings.Contains(","+fields[5]+",", ",ro,") {
			readOnly = true
		}
	}
	if !readOnly {
		return nil, fmt.Errorf("trust bind is not read-only")
	}
	data, err := os.ReadFile("/run/sbxr/ca.pem")
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("invalid public boot CA")
	}
	return x509.ParseCertificate(block.Bytes)
}
