//go:build linux

package daemon

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const maxSystemRootFileBytes = 16 << 20

var systemRootFiles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/pki/tls/cacert.pem",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
}

var systemRootDirectories = []string{
	"/etc/ssl/certs",
	"/etc/pki/tls/certs",
}

func loadUpstreamRoots() (*x509.CertPool, error) {
	roots := x509.NewCertPool()
	loaded := false

	for _, path := range systemRootFiles {
		added, err := appendRootFile(roots, path)
		if err != nil {
			return nil, err
		}

		loaded = loaded || added
	}

	for _, directory := range systemRootDirectories {
		entries, err := os.ReadDir(directory)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("read physical-host root directory %s: %w", directory, err)
		}

		slices.SortFunc(entries, func(left, right os.DirEntry) int {
			return strings.Compare(left.Name(), right.Name())
		})

		for _, entry := range entries {
			added, err := appendRootFile(roots, filepath.Join(directory, entry.Name()))
			if err != nil {
				continue
			}

			loaded = loaded || added
		}
	}

	if !loaded {
		return nil, errors.New("physical-host system roots are unavailable")
	}

	return roots, nil
}

func appendRootFile(roots *x509.CertPool, path string) (bool, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("open physical-host root file %s: %w", path, err)
	}

	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, maxSystemRootFileBytes+1))
	if err != nil {
		return false, fmt.Errorf("read physical-host root file %s: %w", path, err)
	}

	if len(data) > maxSystemRootFileBytes {
		return false, fmt.Errorf("physical-host root file %s exceeds %d bytes", path, maxSystemRootFileBytes)
	}

	return roots.AppendCertsFromPEM(data), nil
}
