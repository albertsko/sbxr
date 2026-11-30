// Package unit installs and controls the per-user sbxr daemon unit.
package unit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	defaultSystemdName = "sbxr.service"
	defaultStopSeconds = 30
)

// The Darwin e2e task links a private job label into its disposable binary.
var defaultLabel = "dev.sbxr.daemon"

// Options configures one user unit installation.
type Options struct {
	Executable  string
	Home        string
	ConfigHome  string
	StateHome   string
	Label       string
	Environment map[string]string
	Logger      *slog.Logger
}

// Status describes the installed user unit.
type Status struct {
	Installed bool
	Loaded    bool
	Running   bool
	PID       int
}

// Manager installs and controls the native user unit.
type Manager struct {
	executable  string
	home        string
	configHome  string
	stateHome   string
	label       string
	environment map[string]string
	logger      *slog.Logger
	goos        string
}

// New returns a native user unit manager.
func New(opts Options) (*Manager, error) {
	if opts.Executable == "" || !filepath.IsAbs(opts.Executable) {
		return nil, fmt.Errorf("unit executable must be absolute: %q", opts.Executable)
	}

	executable, err := filepath.EvalSymlinks(opts.Executable)
	if err != nil {
		return nil, fmt.Errorf("resolve unit executable: %w", err)
	}

	if opts.Home == "" {
		opts.Home, err = os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve unit home directory: %w", err)
		}
	}

	if !filepath.IsAbs(opts.Home) {
		return nil, fmt.Errorf("unit home directory must be absolute: %q", opts.Home)
	}

	if opts.ConfigHome == "" {
		opts.ConfigHome = filepath.Join(opts.Home, ".config")
	}

	if opts.StateHome == "" {
		opts.StateHome = filepath.Join(opts.Home, ".local", "state")
	}

	if !filepath.IsAbs(opts.ConfigHome) || !filepath.IsAbs(opts.StateHome) {
		return nil, errors.New("unit config and state homes must be absolute")
	}

	if opts.Label == "" {
		opts.Label = defaultLabel
	}

	if err := validateLabel(opts.Label); err != nil {
		return nil, err
	}

	environment := make(map[string]string, len(opts.Environment))
	for name, value := range opts.Environment {
		if err := validateEnvironment(name, value); err != nil {
			return nil, err
		}

		environment[name] = value
	}

	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}

	return &Manager{
		executable:  executable,
		home:        opts.Home,
		configHome:  opts.ConfigHome,
		stateHome:   opts.StateHome,
		label:       opts.Label,
		environment: environment,
		logger:      opts.Logger,
		goos:        runtime.GOOS,
	}, nil
}

// Install writes and starts the native user unit.
func (manager *Manager) Install(ctx context.Context) error {
	return manager.install(ctx)
}

// Uninstall intentionally stops the daemon, removes the unit, and reloads the native manager.
func (manager *Manager) Uninstall(ctx context.Context) error {
	return manager.uninstall(ctx)
}

// Start starts the installed user unit.
func (manager *Manager) Start(ctx context.Context) error {
	return manager.start(ctx)
}

// Stop intentionally stops the installed user unit.
func (manager *Manager) Stop(ctx context.Context) error {
	return manager.stop(ctx)
}

// Status returns the native user unit state.
func (manager *Manager) Status(ctx context.Context) (Status, error) {
	return manager.status(ctx)
}

// Path returns the native user unit file path.
func (manager *Manager) Path() string {
	switch manager.goos {
	case "darwin":
		return filepath.Join(manager.home, "Library", "LaunchAgents", manager.label+".plist")
	case "linux":
		return filepath.Join(manager.configHome, "systemd", "user", manager.systemdName())
	default:
		return ""
	}
}

func (manager *Manager) logPath() string {
	return filepath.Join(manager.stateHome, "sbxr", "daemon.log")
}

func (manager *Manager) systemdName() string {
	if manager.label == defaultLabel {
		return defaultSystemdName
	}

	return manager.label + ".service"
}

func validateLabel(label string) error {
	if label == "" || strings.ContainsAny(label, `/\`) || strings.ContainsRune(label, '\x00') {
		return fmt.Errorf("unit label is invalid: %q", label)
	}

	return nil
}

func validateEnvironment(name, value string) error {
	if name == "" || strings.ContainsAny(name, "=\x00") {
		return fmt.Errorf("unit environment name is invalid: %q", name)
	}

	for _, character := range name {
		if character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '_' {
			continue
		}

		return fmt.Errorf("unit environment name is invalid: %q", name)
	}

	if strings.ContainsRune(value, '\x00') || strings.ContainsRune(value, '\n') {
		return fmt.Errorf("unit environment value for %s contains an invalid character", name)
	}

	return nil
}

func writeUnit(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create user unit directory: %w", err)
	}

	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return fmt.Errorf("create temporary user unit: %w", err)
	}

	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()

	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set user unit mode: %w", err)
	}

	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write user unit: %w", err)
	}

	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("sync user unit: %w", err)
	}

	if err := temp.Close(); err != nil {
		return fmt.Errorf("close user unit: %w", err)
	}

	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("replace user unit: %w", err)
	}

	return nil
}

func parsePID(value string) (int, error) {
	pid, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 0, fmt.Errorf("parse unit PID %q: %w", value, err)
	}

	if pid < 0 {
		return 0, fmt.Errorf("unit PID must be non-negative, got %d", pid)
	}

	return pid, nil
}
