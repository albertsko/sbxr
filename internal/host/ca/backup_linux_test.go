package ca

import (
	"context"
	"fmt"

	"github.com/albertsko/sbxr/internal/platform/linux/backupexclude"
)

func realBackupExclude(ctx context.Context, path string) error {
	if err := backupexclude.Exclude(ctx, path); err != nil {
		return fmt.Errorf("apply real backup exclusion: %w", err)
	}

	return nil
}
