package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/mod/semver"
)

// OlderVersion reports whether running is strictly older than current.
// Invalid and development versions cannot be ordered and never trigger detach.
func OlderVersion(running, current string) bool {
	running, current = semanticVersion(running), semanticVersion(current)
	return semver.IsValid(running) && semver.IsValid(current) && semver.Compare(running, current) < 0
}

func semanticVersion(version string) string {
	if !strings.HasPrefix(version, "v") {
		return "v" + version
	}

	return version
}

// Upgrade replaces an older reachable daemon without stopping VM hosts.
// One invocation detaches at most once, even if the native unit respawns the old binary.
func Upgrade(ctx context.Context, client Client, current string) error {
	if !semver.IsValid(semanticVersion(current)) {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	_, observed, err := client.List(ctx)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("probe daemon upgrade: %w", err)
	}

	if !OlderVersion(observed, current) {
		return nil
	}

	err = client.Detach(ctx, observed)

	replaced := errors.Is(err, errVersionChanged) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist)
	if err != nil && !replaced {
		return fmt.Errorf("detach daemon %s: %w", observed, err)
	}

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		_, running, err := client.List(ctx)
		if err == nil && semver.IsValid(semanticVersion(running)) &&
			semver.Compare(semanticVersion(running), semanticVersion(current)) >= 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for daemon upgrade from %s to %s: %w", observed, current, ctx.Err())
		case <-ticker.C:
		}
	}
}
