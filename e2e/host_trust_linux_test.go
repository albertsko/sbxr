//go:build linux

package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// The test runner owns and removes an empty certificate file on a disposable host.
// The daemon reads the ordinary system roots and receives no trust override.
func (s *suite) configureHostTrust() error {
	path := os.Getenv("SBXR_E2E_HOST_ROOT_FILE")
	if path == "" {
		return errors.New("Linux e2e needs SBXR_E2E_HOST_ROOT_FILE in the disposable host trust store")
	}

	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("open fixture root: %w", err)
	}

	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Size() != 0) {
		err = errors.New("fixture root must be an empty regular file")
	}

	if err == nil {
		_, err = file.Write(s.testNetwork.CAPEM)
	}

	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("install fixture root: %w", err)
	}

	return nil
}

func (*suite) cleanupHostTrust(context.Context) error {
	return nil
}
