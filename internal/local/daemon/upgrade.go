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

const (
	upgradeBudget       = 90 * time.Second
	upgradePollInterval = 50 * time.Millisecond
)

// OlderVersion reports whether running is strictly older than current.
// Invalid, shorthand and development versions cannot be ordered and never trigger detach.
func OlderVersion(running, current string) bool {
	order, ok := compareVersions(running, current)
	return ok && order < 0
}

// compareVersions orders two full MAJOR.MINOR.PATCH versions with an optional v prefix.
func compareVersions(running, current string) (int, bool) {
	running, runningOK := fullVersion(running)
	current, currentOK := fullVersion(current)

	if !runningOK || !currentOK {
		return 0, false
	}

	return semver.Compare(running, current), true
}

// fullVersion adds a missing v prefix and rejects the MAJOR and MAJOR.MINOR shorthand semver accepts.
func fullVersion(version string) (string, bool) {
	if !strings.HasPrefix(version, "v") {
		version = "v" + version
	}

	core := strings.TrimSuffix(strings.TrimSuffix(version, semver.Build(version)), semver.Prerelease(version))

	return version, semver.IsValid(version) && strings.Count(core, ".") == 2
}

// Upgrade replaces an older reachable daemon without stopping VM hosts.
// One invocation detaches at most once, even if the native unit respawns the old binary.
func Upgrade(ctx context.Context, client Client, current string) error {
	if _, ok := fullVersion(current); !ok {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, upgradeBudget)
	defer cancel()

	observed, err := discoverVersion(ctx, client)
	if err != nil || observed == "" {
		return err
	}

	return upgradeFrom(ctx, client, observed, current)
}

// UpgradeObserved replaces the daemon that reported observed, and waits for its replacement if it disappears.
func UpgradeObserved(ctx context.Context, client Client, observed, current string) error {
	ctx, cancel := context.WithTimeout(ctx, upgradeBudget)
	defer cancel()

	return upgradeFrom(ctx, client, observed, current)
}

// Unavailable reports a daemon that is not up yet or is closing for replacement.
func Unavailable(err error) bool {
	return absent(err) || interrupted(err)
}

// UpgradeProbeError identifies failure of the initial daemon status observation.
type UpgradeProbeError struct{ Err error }

func (e *UpgradeProbeError) Error() string { return "probe daemon upgrade: " + e.Err.Error() }
func (e *UpgradeProbeError) Unwrap() error { return e.Err }

// discoverVersion returns the running daemon version, or "" when no daemon runs.
// An interrupted probe means another CLI is detaching the daemon, so discovery waits for its replacement.
func discoverVersion(ctx context.Context, client Client) (string, error) {
	ticker := time.NewTicker(upgradePollInterval)
	defer ticker.Stop()

	detaching := false

	for {
		version, err := client.Observe(ctx)

		switch {
		case err == nil:
			return version, nil
		case interrupted(err):
			detaching = true
		case absent(err) && !detaching:
			return "", nil
		case !absent(err):
			return "", &UpgradeProbeError{Err: err}
		}

		select {
		case <-ctx.Done():
			return "", fmt.Errorf("wait for detaching daemon: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func upgradeFrom(ctx context.Context, client Client, observed, current string) error {
	if !OlderVersion(observed, current) {
		return nil
	}

	err := client.Detach(ctx, observed)
	if err != nil && !errors.Is(err, errVersionChanged) && !Unavailable(err) {
		return fmt.Errorf("detach daemon %s: %w", observed, err)
	}

	ticker := time.NewTicker(upgradePollInterval)
	defer ticker.Stop()

	for {
		running, _ := client.Observe(ctx)
		if order, ok := compareVersions(running, current); ok && order >= 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for daemon upgrade from %s to %s: %w", observed, current, ctx.Err())
		case <-ticker.C:
		}
	}
}

// interrupted reports a request cut off by a daemon that is closing its connections.
func interrupted(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func absent(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}
