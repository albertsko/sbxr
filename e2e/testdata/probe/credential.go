package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"strings"
)

func credential(key string) {
	if _, ok := os.LookupEnv(key); ok {
		panic("credential variable reached guest")
	}

	for _, entry := range os.Environ() {
		if strings.Contains(entry, "disposable-fixture-value") {
			panic("credential value reached guest")
		}
	}

	const bundle = "/run/sbxr-ca.pem"

	for _, name := range []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE"} {
		if os.Getenv(name) != bundle {
			panic(name + " does not point to the boot CA bundle")
		}
	}

	data, err := os.ReadFile(bundle)
	if err != nil {
		panic(err)
	}

	// The probe image has no system certificates. Only this boot's CA belongs here.
	data = bytes.TrimSpace(data)

	block, rest := pem.Decode(data)
	if !bytes.HasPrefix(data, []byte("-----BEGIN CERTIFICATE-----")) || block == nil || len(rest) != 0 {
		panic("expected one public certificate")
	}

	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		panic(err)
	}

	if err := ca.CheckSignatureFrom(ca); err != nil {
		panic(err)
	}

	if _, err := ca.Verify(x509.VerifyOptions{}); err != nil {
		panic(err)
	}

	fmt.Printf("%x\n", sha256.Sum256(ca.RawSubjectPublicKeyInfo))
}
