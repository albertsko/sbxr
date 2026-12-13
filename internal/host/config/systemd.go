package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const loginUnit = "sbxr-login.service"

// Linux resolves installation symlinks in os.Executable. Keep the invocation
// path across upgrades, but never trust argv[0] to identify a different file.
func systemdExecutable(executable string, args []string) string {
	if len(args) == 0 || args[0] == "" {
		return executable
	}

	path, err := exec.LookPath(args[0])
	if err != nil {
		return executable
	}

	path, err = filepath.Abs(path)
	if err != nil {
		return executable
	}

	// systemd rejects these characters in executable names even when quoted.
	if !utf8.ValidString(path) || strings.ContainsAny(path, "\"'\\") || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return executable
	}

	actual, err := os.Stat(executable)
	if err != nil {
		return executable
	}

	invoked, err := os.Stat(path) //nolint:gosec // Only compare file identity before accepting the invocation path.
	if err != nil || !os.SameFile(actual, invoked) {
		return executable
	}

	return path
}

func (s Store) systemdUnit(executable string) []byte {
	// Disable command variable expansion with ":" and escape systemd specifiers.
	quote := func(value string) string {
		return strconv.Quote(strings.ReplaceAll(value, "%", "%%"))
	}

	// Keep the daemon and owners alive even if one of the login starts fails.
	return fmt.Appendf(nil, `[Unit]
Description=Start sbxr VMs at login

[Service]
Type=exec
RemainAfterExit=yes
SuccessExitStatus=1
Environment=%s
Environment=%s
Environment=%s
ExecStart=%s _owner --login

[Install]
WantedBy=default.target
`, quote("XDG_CONFIG_HOME="+filepath.Dir(s.Config)), quote("XDG_STATE_HOME="+filepath.Dir(s.State)),
		quote("XDG_CACHE_HOME="+filepath.Dir(s.Cache)), quote(":"+executable))
}

func wantedTarget(enabled bool) string {
	if !enabled {
		return ""
	}

	return "../" + loginUnit
}

func loginLink(unit string) string {
	return filepath.Join(filepath.Dir(unit), "default.target.wants", loginUnit)
}

func loginTarget(unit string) (string, error) {
	target, err := os.Readlink(loginLink(unit))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read systemd login link: %w", err)
	}

	return target, nil
}

// Enable for the next user-manager startup without contacting the current manager.
func updateLoginLink(unit string, enabled bool, commit func() error) error {
	previous, err := loginTarget(unit)
	if err != nil {
		return err
	}

	next := wantedTarget(enabled)
	if previous == next {
		return commit()
	}

	path := loginLink(unit)
	if previous != "" {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove systemd login link: %w", err)
		}
	}

	if next != "" {
		if err := createLoginLink(path, next); err != nil {
			return errors.Join(err, createLoginLink(path, previous))
		}
	}

	if err := commit(); err != nil {
		if next != "" {
			err = errors.Join(err, os.Remove(path))
		}

		return errors.Join(err, createLoginLink(path, previous))
	}

	return nil
}

func createLoginLink(path, target string) error {
	if target == "" {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create systemd wants directory: %w", err)
	}

	if err := os.Symlink(target, path); err != nil {
		return fmt.Errorf("enable systemd login: %w", err)
	}

	return nil
}
