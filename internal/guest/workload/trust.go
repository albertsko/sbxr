package workload

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const (
	maxTrustBundle = 4 << 20
	trustDirectory = "/run/sbxr"
)

func prepareTrust(root, run string, caPEM, fallbackPEM []byte) error {
	return prepareTrustFrom(root, run, caPEM, func() ([]byte, error) { return fallbackPEM, nil })
}

func prepareTrustFrom(root, run string, caPEM []byte, fallback func() ([]byte, error)) error {
	if caPEM == nil {
		return nil
	}

	if err := validatePublicCA(caPEM); err != nil {
		return err
	}

	bundle, err := imageTrustBundle(root)
	if err != nil {
		return err
	}

	if bundle == nil {
		bundle, err = fallback()
		if err != nil {
			return fmt.Errorf("read fallback trust bundle: %w", err)
		}
	}

	if !validTrustBundle(bundle) {
		return errors.New("invalid public trust bundle")
	}

	bundle = append(append(bytes.Clone(bundle), '\n'), caPEM...)

	// #nosec G301 -- Workload users must be able to read these public certificates.
	if err := os.MkdirAll(run, 0o755); err != nil {
		return fmt.Errorf("create trust directory: %w", err)
	}

	// #nosec G302 -- Public trust directory must be traversable by every image user.
	if err := os.Chmod(run, 0o755); err != nil {
		return fmt.Errorf("protect trust directory: %w", err)
	}

	for name, contents := range map[string][]byte{"ca.pem": caPEM, "ca-bundle.pem": bundle} {
		// #nosec G302 -- Public certificates are intentionally world-readable and immutable.
		file, err := os.OpenFile(filepath.Join(run, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
		if err != nil {
			return fmt.Errorf("create trust file: %w", err)
		}

		_, writeErr := file.Write(contents)
		if err := errors.Join(writeErr, file.Chmod(0o444), file.Close()); err != nil {
			return fmt.Errorf("write trust file: %w", err)
		}
	}

	return nil
}

func validatePublicCA(data []byte) error {
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 ||
		!bytes.HasPrefix(
			bytes.TrimSpace(data),
			[]byte("-----BEGIN CERTIFICATE-----"),
		) || len(bytes.TrimSpace(rest)) != 0 || bytes.Count(data, []byte("-----BEGIN")) != 1 {
		return errors.New("VM CA must contain exactly one public certificate")
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !cert.IsCA || !cert.BasicConstraintsValid || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return errors.New("invalid VM CA certificate")
	}

	return nil
}

func imageTrustBundle(root string) ([]byte, error) {
	view, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open image trust root: %w", err)
	}
	defer func() { _ = view.Close() }()

	for _, name := range []string{
		"etc/ssl/certs/ca-certificates.crt",
		"etc/ssl/cert.pem",
		"etc/pki/tls/certs/ca-bundle.crt",
		"etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
	} {
		parent, err := imagePath(view, path.Dir(name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("resolve image trust directory: %w", err)
		}

		if _, err := view.Lstat(path.Join(parent, path.Base(name))); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("inspect image trust bundle: %w", err)
		}

		resolved, err := imagePath(view, name)
		if err != nil {
			return nil, fmt.Errorf("resolve image trust bundle: %w", err)
		}

		return readTrustBundle(view, resolved)
	}

	return nil, nil
}

func readTrustBundle(view *os.Root, name string) ([]byte, error) {
	info, err := view.Stat(name)
	if err != nil {
		return nil, fmt.Errorf("stat image trust bundle: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() > maxTrustBundle {
		return nil, errors.New("image trust bundle must be a regular file of at most 4 MiB")
	}

	if info.Mode().Perm()&0o444 == 0 {
		return nil, errors.New("image trust bundle has no read permission")
	}

	file, err := view.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open image trust bundle: %w", err)
	}

	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, maxTrustBundle+1))
	if err != nil {
		return nil, fmt.Errorf("read image trust bundle: %w", err)
	}

	return data, nil
}

func validTrustBundle(data []byte) bool {
	if len(data) == 0 || len(data) > maxTrustBundle {
		return false
	}

	count := 0

	for {
		start := bytes.Index(data, []byte("-----BEGIN"))
		if start < 0 {
			return count > 0
		}

		if start > 0 && data[start-1] != '\n' {
			return false
		}

		block, rest := pem.Decode(data[start:])
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 ||
			bytes.Count(data[start:len(data)-len(rest)], []byte("-----BEGIN")) != 1 {
			return false
		}

		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return false
		}

		count++
		data = rest
	}
}

func trustEnv(env []string) []string {
	names := []string{
		"SSL_CERT_FILE",
		"REQUESTS_CA_BUNDLE",
		"CURL_CA_BUNDLE",
		"GIT_SSL_CAINFO",
		"PIP_CERT",
		"AWS_CA_BUNDLE",
		"CARGO_HTTP_CAINFO",
		"DENO_CERT",
		"NODE_EXTRA_CA_CERTS",
	}

	result := make([]string, 0, len(env)+len(names))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(names, name) {
			result = append(result, entry)
		}
	}

	for _, name := range names {
		target := "/run/sbxr/ca-bundle.pem"
		if name == "NODE_EXTRA_CA_CERTS" {
			target = "/run/sbxr/ca.pem"
		}

		result = append(result, name+"="+target)
	}

	return result
}
