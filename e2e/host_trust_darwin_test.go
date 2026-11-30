//go:build darwin

package e2e

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (s *suite) configureHostTrust() error {
	if s.testNetwork == nil {
		return errors.New("test network is unavailable")
	}

	block, rest := pem.Decode(s.testNetwork.CAPEM)
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		return errors.New("test network CA is not one certificate")
	}

	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return fmt.Errorf("parse test network CA: %w", err)
	}

	mozilla, err := os.ReadFile(filepath.Join(s.repoRoot, "internal", "host", "roots", "mozilla.pem"))
	if err != nil {
		return fmt.Errorf("read pinned Mozilla roots: %w", err)
	}

	bundlePath := filepath.Join(s.root, "upstream-roots.pem")

	bundle := make([]byte, 0, len(mozilla)+1+len(s.testNetwork.CAPEM))
	bundle = append(bundle, mozilla...)
	bundle = append(bundle, '\n')
	bundle = append(bundle, s.testNetwork.CAPEM...)

	if err := os.WriteFile(bundlePath, bundle, 0o600); err != nil {
		return fmt.Errorf("write isolated upstream roots: %w", err)
	}

	environment := environmentMap(s.env)
	environment["SSL_CERT_FILE"] = bundlePath
	delete(environment, "SSL_CERT_DIR")

	if godebug := environment["GODEBUG"]; godebug != "" {
		environment["GODEBUG"] = strings.TrimSuffix(godebug, ",") + ",x509sslcertoverrideplatform=1"
	} else {
		environment["GODEBUG"] = "x509sslcertoverrideplatform=1"
	}

	s.env = sortedEnvironment(environment)

	return nil
}

func (*suite) cleanupHostTrust(context.Context) error {
	return nil
}
