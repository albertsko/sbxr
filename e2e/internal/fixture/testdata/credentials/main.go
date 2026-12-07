// Static guest-side probe for the credential image and nested Docker contracts.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type result struct {
	Protocol, Header, Issuer, Root, PID string
	Status                              int
	ErrorBody                           string
	ResponseHeaders                     map[string][]string
	Reused, Trust                       bool
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	switch os.Args[1] {
	case "environment":
		fmt.Println(strings.Join(os.Environ(), "\n"))
		return nil
	case "unchanged":
		return unchanged(false)
	case "stop":
		pid, err := strconv.Atoi(os.Args[2])
		if err != nil {
			return err
		}
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			return err
		}
		// PID 1 exit kills this exec too. The host checks its 137 status before repair exec.
		select {}
	case "initial-result":
		conn, err := initialConnection()
		if err != nil {
			return err
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
		_, err = io.Copy(os.Stdout, conn)
		return err
	}
	protocol := os.Args[2]
	protocols := new(http.Protocols)
	protocols.SetHTTP1(protocol == "http1")
	protocols.SetHTTP2(protocol == "http2")
	transport := &http.Transport{Protocols: protocols, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	if os.Args[1] == "session" {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			r, err := request(client)
			if err != nil {
				return err
			}
			if err := json.MarshalWrite(os.Stdout, r); err != nil {
				return err
			}
			fmt.Println()
		}
		return scanner.Err()
	}
	if os.Args[1] == "initial" {
		_ = os.Remove("/tmp/credential.sock")
		listener, err := net.Listen("unix", "/tmp/credential.sock")
		if err != nil {
			return err
		}
		defer listener.Close()
		var r result
		// Keep a no-rule scratch workload alive so its expected TLS failure cannot kill a concurrent exec.
		if _, err := os.Stat("/run/sbxr/ca.pem"); err == nil {
			r, err = request(client)
			if err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		err = json.MarshalWrite(conn, r)
		conn.Close()
		if err != nil {
			return err
		}
		select {}
	}
	r, err := request(client)
	if err != nil {
		return err
	}
	return json.MarshalWrite(os.Stdout, r)
}

func request(client *http.Client) (result, error) {
	r := result{PID: strconv.Itoa(os.Getpid())}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Every connection must first obtain a same-name DNS grant through the guest resolver.
	if _, err := net.DefaultResolver.LookupHost(ctx, "httpbingo.org"); err != nil {
		return r, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://httpbingo.org/headers", nil)
	if err != nil {
		return r, err
	}
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { r.Reused = info.Reused }}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	response, err := client.Do(req)
	if err != nil {
		return r, err
	}
	defer response.Body.Close()
	r.Protocol, r.Status = response.Proto, response.StatusCode
	if response.StatusCode == 502 {
		r.ResponseHeaders = response.Header.Clone()
		body, err := io.ReadAll(response.Body)
		r.ErrorBody = string(body)
		return r, err
	}
	if response.StatusCode != 200 {
		return r, fmt.Errorf("unexpected HTTP status %d", response.StatusCode)
	}
	var echo struct {
		Headers map[string][]string `json:"headers"`
	}
	if err := json.UnmarshalRead(response.Body, &echo); err != nil {
		return r, err
	}
	r.Header = strings.Join(echo.Headers["Authorization"], ",")
	if response.TLS == nil || len(response.TLS.VerifiedChains) == 0 {
		return r, fmt.Errorf("unverified TLS")
	}
	r.Issuer = response.TLS.PeerCertificates[0].Issuer.CommonName
	data, err := os.ReadFile("/run/sbxr/ca.pem")
	if os.IsNotExist(err) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return r, fmt.Errorf("missing CA PEM")
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return r, err
	}
	chain := response.TLS.VerifiedChains[0]
	if !bytes.Equal(chain[len(chain)-1].Raw, ca.Raw) {
		return r, fmt.Errorf("wrong boot CA")
	}
	r.Root = fmt.Sprintf("%x", sha256.Sum256(ca.Raw))
	if err := trust(); err != nil {
		return r, err
	}
	r.Trust = true
	// A different public HTTPS name exercises retained image roots or the Mozilla fallback.
	public, err := client.Get("https://example.com/")
	if err != nil {
		return r, err
	}
	_, copyErr := io.Copy(io.Discard, public.Body)
	public.Body.Close()
	if copyErr != nil {
		return r, copyErr
	}
	if public.TLS == nil || len(public.TLS.VerifiedChains) == 0 ||
		public.TLS.PeerCertificates[0].Issuer.CommonName == "sbxr boot CA" {
		return r, fmt.Errorf("public roots not retained")
	}
	return r, nil
}

func trust() error {
	if os.Getuid() != 123 {
		return fmt.Errorf("probe is not the non-root workload")
	}
	for _, path := range []string{"/run/sbxr/ca.pem", "/run/sbxr/ca-bundle.pem"} {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.Mode().Perm() != 0444 {
			return fmt.Errorf("trust mode is not 0444")
		}
		var fs unix.Statfs_t
		if err := unix.Statfs(path, &fs); err != nil {
			return err
		}
		if fs.Type != 0x01021994 {
			return fmt.Errorf("trust is not tmpfs")
		}
		file, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err == nil {
			file.Close()
			return fmt.Errorf("trust is writable")
		}
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	ro := false
	for line := range strings.SplitSeq(string(mounts), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 6 && fields[4] == "/run/sbxr" && strings.Contains(","+fields[5]+",", ",ro,") {
			ro = true
		}
	}
	if !ro {
		return fmt.Errorf("trust mount is not read-only")
	}
	// Nested Docker opts into only SSL_CERT_FILE. VM workloads receive all effective CA variables.
	if os.Getenv("SSL_CERT_FILE") != "/run/sbxr/ca-bundle.pem" {
		return fmt.Errorf("wrong SSL_CERT_FILE")
	}
	if os.Args[1] != "nested" {
		for _, key := range []string{
			"REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "PIP_CERT",
			"AWS_CA_BUNDLE", "CARGO_HTTP_CAINFO", "DENO_CERT",
		} {
			if os.Getenv(key) != "/run/sbxr/ca-bundle.pem" {
				return fmt.Errorf("wrong %s", key)
			}
		}
		if os.Getenv("NODE_EXTRA_CA_CERTS") != "/run/sbxr/ca.pem" {
			return fmt.Errorf("wrong NODE_EXTRA_CA_CERTS")
		}
	}
	original, err := os.ReadFile("/image-original.pem")
	if err != nil {
		return err
	}
	snapshot, err := os.ReadFile("/original-trust.json")
	if err != nil {
		return err
	}
	var hashes map[string]string
	if err := json.Unmarshal(snapshot, &hashes); err != nil {
		return err
	}
	hasOriginal := false
	for path, hash := range hashes {
		if !strings.HasPrefix(path, "/run/") && hash != "absent" {
			hasOriginal = true
		}
	}
	bundle, err := os.ReadFile("/run/sbxr/ca-bundle.pem")
	if err != nil {
		return err
	}
	decoded := 0
	for len(original) > 0 {
		block, rest := pem.Decode(original)
		if block == nil {
			break
		}
		original = rest
		if block.Type != "CERTIFICATE" {
			return fmt.Errorf("original roots contain non-certificate PEM")
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return fmt.Errorf("invalid original root")
		}
		decoded++
		if !bytes.Contains(bundle, pem.EncodeToMemory(block)) {
			return fmt.Errorf("original root missing from effective bundle")
		}
	}
	if hasOriginal && decoded == 0 {
		return fmt.Errorf("snapshot requires at least one original root")
	}

	return unchanged(true)
}

func unchanged(active bool) error {
	data, err := os.ReadFile("/original-trust.json")
	if err != nil {
		return err
	}
	var hashes map[string]string
	if err := json.Unmarshal(data, &hashes); err != nil {
		return err
	}
	for path, want := range hashes {
		if active && strings.HasPrefix(path, "/run/") {
			continue
		}
		data, err := os.ReadFile(path)
		if want == "absent" {
			if !os.IsNotExist(err) {
				return fmt.Errorf("CA persisted at %s", path)
			}
			continue
		}
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != want {
			return fmt.Errorf("image CA changed at %s", path)
		}
	}
	return nil
}

// initialConnection tolerates exec reaching the socket before the initial workload listens.
func initialConnection() (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", "/tmp/credential.sock")
		if err == nil {
			return conn, nil
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
