//go:build !linux

package agent

import (
	"errors"
	"fmt"
)

func kernelRelease() (string, error) {
	return "", fmt.Errorf("read kernel release: %w", errors.ErrUnsupported)
}
