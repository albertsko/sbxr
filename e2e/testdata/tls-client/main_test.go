package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestTrustAndProof(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "tls-client")
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build client: %v\n%s", err, output)
	}
	for _, name := range []string{"upstream_only", "combined", "bad_status", "bad_body", "proof_write", "connection"} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if name == "bad_status" {
					w.WriteHeader(http.StatusForbidden)
				}
				body := "sbxr-e2e-https-ok"
				if name == "bad_body" {
					body = "wrong response"
				}
				if _, err := io.WriteString(w, body); err != nil {
					t.Error(err)
				}
			}))
			server.Config.ErrorLog = log.New(io.Discard, "", 0)
			server.StartTLS()
			defer server.Close()

			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			template := server.Certificate()
			template.SignatureAlgorithm = x509.ECDSAWithSHA256
			template.PublicKey = &key.PublicKey
			der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
			if err != nil {
				t.Fatal(err)
			}
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
			if name != "upstream_only" {
				ca = append(ca, pem.EncodeToMemory(&pem.Block{
					Type: "CERTIFICATE", Bytes: server.Certificate().Raw,
				})...)
			}
			directory := t.TempDir()
			bundle := filepath.Join(directory, "ca.pem")
			if err := os.WriteFile(bundle, ca, 0o600); err != nil {
				t.Fatal(err)
			}
			proof := filepath.Join(directory, "proof")
			if name == "proof_write" {
				proof = filepath.Join(directory, "missing", "proof")
			}
			if name == "connection" {
				server.Close()
			}
			wantCode := 1
			if name == "combined" {
				wantCode = 0
			}
			if name == "upstream_only" {
				wantCode = 2
			}
			output, commandErr := exec.CommandContext(t.Context(), binary, bundle, server.URL, proof).CombinedOutput()
			gotCode := 0
			if commandErr != nil {
				exit, ok := errors.AsType[*exec.ExitError](commandErr)
				if !ok {
					t.Fatal(commandErr)
				}
				gotCode = exit.ExitCode()
			}
			if gotCode != wantCode {
				t.Fatalf("exit code = %d, want %d\n%s", gotCode, wantCode, output)
			}
			err = run(t.Context(), bundle, server.URL, proof)
			if name != "combined" {
				if err == nil {
					t.Fatal("expected failure")
				}
				if name == "upstream_only" {
					if _, ok := errors.AsType[x509.UnknownAuthorityError](err); !ok {
						t.Fatalf("expected untrusted CA, got %v", err)
					}
				}
				if _, err := os.Stat(proof); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failure produced proof: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(proof)
			if err != nil || string(data) != "go-ok\n" {
				t.Fatalf("proof = %q, error = %v", data, err)
			}
		})
	}
}
