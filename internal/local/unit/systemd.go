//go:build linux

package unit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func (manager *Manager) install(ctx context.Context) error {
	if err := writeUnit(manager.Path(), manager.systemdUnit()); err != nil {
		return err
	}

	if err := manager.systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}

	return manager.systemctl(ctx, "enable", "--now", defaultSystemdName)
}

func (manager *Manager) uninstall(ctx context.Context) error {
	status, err := manager.status(ctx)
	if err != nil {
		return err
	}

	if status.Loaded {
		if err := manager.systemctl(ctx, "disable", "--now", defaultSystemdName); err != nil {
			return err
		}
	}

	if err := os.Remove(manager.Path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove systemd user unit: %w", err)
	}

	return manager.systemctl(ctx, "daemon-reload")
}

func (manager *Manager) start(ctx context.Context) error {
	return manager.systemctl(ctx, "start", defaultSystemdName)
}

func (manager *Manager) stop(ctx context.Context) error {
	return manager.systemctl(ctx, "stop", defaultSystemdName)
}

func (manager *Manager) status(ctx context.Context) (Status, error) {
	_, statErr := os.Stat(manager.Path())
	installed := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return Status{}, fmt.Errorf("inspect systemd user unit: %w", statErr)
	}

	output, err := exec.CommandContext(
		ctx,
		"systemctl",
		"--user",
		"show",
		"--property=LoadState",
		"--property=ActiveState",
		"--property=MainPID",
		defaultSystemdName,
	).CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return Status{Installed: installed}, nil
		}

		return Status{}, fmt.Errorf("inspect systemd user unit: %w", err)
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
		return fmt.Errorf("systemctl %s: %w: %s", strings.Join(commandArgs, " "), err, strings.TrimSpace(string(output)))
	}

	return nil
}

func (manager *Manager) systemdUnit() []byte {
	logPath := filepath.ToSlash(manager.logPath())
	executable := systemdQuote(manager.executable)

	content := `[Unit]
Description=sbxr per-user daemon

[Service]
Type=exec
ExecStart=` + executable + ` __daemon
Restart=on-failure
RestartSec=1s
KillMode=process
TimeoutStopSec=` + strconv.Itoa(defaultStopSeconds) + `s
UMask=0077
SyslogIdentifier=sbxr
StandardOutput=append:` + systemdQuote(logPath) + `
StandardError=append:` + systemdQuote(logPath) + `

[Install]
WantedBy=default.target
`

	return []byte(content)
}

func systemdQuote(value string) string {
	escaped := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		`%`, `%%`,
	).Replace(value)

	return `"` + escaped + `"`
}
