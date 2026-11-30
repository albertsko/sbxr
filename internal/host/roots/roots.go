// Package roots provides the pinned Mozilla trust bundle used for guest containers and builds.
package roots

import (
	"bytes"
	"crypto/x509"
	_ "embed"
	"errors"
)

//go:embed mozilla.pem
var mozillaPEM []byte

// PEM returns an independent copy of the pinned Mozilla trust bundle.
func PEM() []byte {
	return bytes.Clone(mozillaPEM)
}

// Pool parses the pinned Mozilla trust bundle.
func Pool() (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(mozillaPEM) {
		return nil, errors.New("parse pinned Mozilla trust bundle")
	}

	return pool, nil
}
