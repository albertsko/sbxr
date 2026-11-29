//go:build darwin

package daemon

import (
	"crypto/x509"
	"errors"
	"fmt"
)

func loadUpstreamRoots() (*x509.CertPool, error) {
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("load physical-host system roots: %w", err)
	}

	if roots == nil {
		return nil, errors.New("physical-host system roots are unavailable")
	}

	return roots, nil
}
