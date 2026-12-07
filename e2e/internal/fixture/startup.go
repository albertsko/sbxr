package fixture

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// WaitForControl observes the socket created after the VM host acquires ownership.
func WaitForControl(ctx context.Context, socket string) error {
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()

	for {
		info, err := os.Lstat(socket)
		if err == nil && info.Mode()&os.ModeSocket != 0 {
			return nil
		}

		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("observe control socket: %w", err)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for control socket: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
