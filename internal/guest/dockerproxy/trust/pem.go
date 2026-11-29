package trust

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
)

func validateCertificateBundle(bundle []byte) error {
	remaining := bundle
	certificates := 0

	for len(bytes.TrimSpace(remaining)) > 0 {
		block, rest := pem.Decode(remaining)
		if block == nil {
			return errors.New("certificate bundle contains malformed PEM")
		}

		remaining = rest

		if block.Type != "CERTIFICATE" {
			return errors.New("certificate bundle contains a non-certificate PEM block")
		}

		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return errors.New("certificate bundle contains an invalid certificate")
		}

		certificates++
	}

	if certificates == 0 {
		return errors.New("certificate bundle contains no certificates")
	}

	return nil
}
