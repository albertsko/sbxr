package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

const unknownAuthorityExitCode = 42

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: tls-client CA_BUNDLE URL PROOF")
		os.Exit(1)
	}
	if err := run(context.Background(), os.Args[1], os.Args[2], os.Args[3]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
			fmt.Fprintln(os.Stderr, "tls-client: unknown authority")
			os.Exit(unknownAuthorityExitCode)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, bundle, target, proof string) error {
	data, err := os.ReadFile(bundle)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(data) {
		return errors.New("CA bundle contains no certificates")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	body, readErr := io.ReadAll(response.Body)
	if err := errors.Join(readErr, response.Body.Close()); err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("sbxr-e2e-https-ok")) {
		return fmt.Errorf("unexpected response: %s", response.Status)
	}
	return os.WriteFile(proof, []byte("go-ok\n"), 0o600)
}
