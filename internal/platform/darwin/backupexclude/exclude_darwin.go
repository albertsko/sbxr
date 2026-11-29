// Package backupexclude sets and verifies Time Machine exclusions.
package backupexclude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const tmutilPath = "/usr/bin/tmutil"

// Exclude sets and verifies a fixed-path Time Machine exclusion.
func Exclude(ctx context.Context, path string) error {
	if err := validateDirectory(path); err != nil {
		return err
	}

	command := exec.CommandContext(ctx, tmutilPath, "addexclusion", path)

	command.Stderr = new(bytes.Buffer)
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("exclude private CA directory from Time Machine: %w", ctx.Err())
		}

		return errors.New("exclude private CA directory from Time Machine")
	}

	command = exec.CommandContext(ctx, tmutilPath, "isexcluded", path)

	output, err := command.Output()
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("verify private CA Time Machine exclusion: %w", ctx.Err())
		}

		return errors.New("verify private CA Time Machine exclusion")
	}

	line := strings.TrimSpace(string(output))
	if !strings.HasPrefix(line, "[Excluded]") {
		return errors.New("private CA directory is not excluded from Time Machine")
	}

	return nil
}

func validateDirectory(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("backup exclusion path must be absolute")
	}

	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect backup exclusion path: %w", err)
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("backup exclusion path is not a real directory")
	}

	return nil
}
