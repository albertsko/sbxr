//go:build linux

package unit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func (manager *Manager) install(ctx context.Context) error {
	if err := validateSystemdExecutable(manager.executable); err != nil {
		return err
	}

	if err := manager.prepareLog(); err != nil {
		return err
	}

	if err := writeUnit(manager.Path(), manager.systemdUnit()); err != nil {
		return err
	}

	if err := manager.systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}

	return manager.systemctl(ctx, "enable", "--now", manager.systemdName())
}

func (manager *Manager) uninstall(ctx context.Context) error {
	status, err := manager.status(ctx)
	if err != nil {
		return err
	}

	if status.Loaded {
		if err := manager.systemctl(ctx, "stop", manager.systemdName()); err != nil && !manager.systemdUnitGone(err) {
			return err
		}
	}
	// Disabling removes linked units from the search path, so stop before removing their links.
	if err := manager.systemctl(ctx, "disable", manager.systemdName()); err != nil && !manager.systemdUnitGone(err) {
		return err
	}

	if err := os.Remove(manager.Path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove systemd user unit: %w", err)
	}

	return manager.systemctl(ctx, "daemon-reload")
}

func (manager *Manager) start(ctx context.Context) error {
	return manager.systemctl(ctx, "start", manager.systemdName())
}

func (manager *Manager) stop(ctx context.Context) error {
	return manager.systemctl(ctx, "stop", manager.systemdName())
}

func (manager *Manager) status(ctx context.Context) (Status, error) {
	_, statErr := os.Stat(manager.Path())

	installed := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return Status{}, fmt.Errorf("inspect systemd user unit: %w", statErr)
	}

	//nolint:gosec // The systemctl command is fixed and systemdName validates the configured unit label.
	output, err := exec.CommandContext(
		ctx,
		"systemctl",
		"--user",
		"show",
		"--property=LoadState",
		"--property=ActiveState",
		"--property=MainPID",
		manager.systemdName(),
	).CombinedOutput()
	if err != nil {
		return Status{
			Installed: installed, Loaded: false, Running: false, PID: 0,
		}, fmt.Errorf(
			"inspect systemd user unit: %w: %s",
			err,
			strings.TrimSpace(string(output)),
		)
	}

	values := make(map[string]string, 3)

	for line := range strings.Lines(string(output)) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			values[key] = value
		}
	}

	pid, err := parsePID(values["MainPID"])
	if err != nil {
		return Status{}, err
	}

	return Status{
		Installed: installed,
		Loaded:    values["LoadState"] == "loaded",
		Running:   values["ActiveState"] == "active",
		PID:       pid,
	}, nil
}

func (manager *Manager) systemctl(ctx context.Context, args ...string) error {
	commandArgs := append([]string{"--user"}, args...)

	output, err := exec.CommandContext(ctx, "systemctl", commandArgs...).CombinedOutput()
	if err != nil {
		return fmt.Errorf(
			"systemctl %s: %w: %s",
			strings.Join(commandArgs, " "),
			err,
			strings.TrimSpace(string(output)),
		)
	}

	return nil
}

func (manager *Manager) systemdUnit() []byte {
	logPath := filepath.ToSlash(manager.logPath())
	executable := systemdQuote(manager.executable)
	// The executable path is not environment-expanded, but argv[0] is unless ':' disables it.
	if strings.ContainsRune(manager.executable, '$') {
		executable = ":" + executable
	}

	var content strings.Builder

	content.WriteString(`[Unit]
Description=sbxr per-user daemon

[Service]
Type=exec
ExecStart=`)
	content.WriteString(executable)
	content.WriteString(` __daemon
Restart=on-failure
RestartSec=1s
KillMode=process
TimeoutStopSec=`)
	content.WriteString(strconv.Itoa(defaultStopSeconds))
	content.WriteString(`s
UMask=0077
SyslogIdentifier=sbxr
`)

	for _, name := range slices.Sorted(maps.Keys(manager.environment)) {
		content.WriteString("Environment=")
		content.WriteString(systemdQuote(name + "=" + manager.environment[name]))
		content.WriteByte('\n')
	}

	content.WriteString(`
StandardOutput=append:`)
	content.WriteString(systemdEscapePath(logPath))
	content.WriteString(`
StandardError=append:`)
	content.WriteString(systemdEscapePath(logPath))
	content.WriteString(`

[Install]
WantedBy=default.target
`)

	return []byte(content.String())
}

func systemdQuote(value string) string {
	escaped := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		`%`, `%%`,
		"\n", `\n`,
		"\r", `\r`,
		"\t", `\t`,
	).Replace(value)

	return `"` + escaped + `"`
}

func systemdEscapePath(path string) string {
	const hex = "0123456789abcdef"

	var escaped strings.Builder
	escaped.Grow(len(path))

	for index := range len(path) {
		character := path[index]

		switch {
		case character == '%':
			escaped.WriteString("%%")
		case character == '/' || character == '.' || character == '_' || character == '-',
			character >= '0' && character <= '9',
			character >= 'A' && character <= 'Z',
			character >= 'a' && character <= 'z':
			escaped.WriteByte(character)
		default:
			escaped.WriteString(`\x`)
			escaped.WriteByte(hex[character>>4])
			escaped.WriteByte(hex[character&0x0f])
		}
	}

	return escaped.String()
}

func (manager *Manager) systemdUnitGone(err error) bool {
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exit.ExitCode() != 5 {
		return false
	}

	_, statErr := os.Lstat(manager.Path())

	return errors.Is(statErr, os.ErrNotExist)
}
