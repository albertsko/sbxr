// Package unit installs and controls the per-user sbxr daemon unit.
package unit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/local/paths"
	"golang.org/x/sys/unix"
)

const (
	defaultSystemdName = "sbxr.service"
	defaultStopSeconds = 30
)

// ErrReloadRequired means a running unit kept its loaded configuration after installation.
var ErrReloadRequired = errors.New("running daemon configuration requires reload")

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
	Installed bool `json:"installed"`
	Loaded    bool `json:"loaded"`
	Running   bool `json:"running"`
	PID       int  `json:"pid"`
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

	executable, err := ExecutablePath(opts.Executable)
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
// ErrReloadRequired means the file was written but the running job needs an explicit reload.
func (manager *Manager) Install(ctx context.Context) error {
	lock, err := manager.lockMutation(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	return manager.install(ctx)
}

// Uninstall intentionally stops the daemon, removes the unit, and reloads the native manager.
func (manager *Manager) Uninstall(ctx context.Context) error {
	lock, err := manager.lockMutation(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	return manager.uninstall(ctx)
}

// Start starts the installed user unit.
func (manager *Manager) Start(ctx context.Context) error {
	lock, err := manager.lockMutation(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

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
	if manager.label == "dev.sbxr.daemon" {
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

// ExecutablePath returns the absolute invocation path without resolving symlinks.
func ExecutablePath(argv0 string) (string, error) {
	if argv0 == "" {
		return "", errors.New("executable invocation path is empty")
	}

	path := argv0
	if !strings.ContainsRune(path, filepath.Separator) {
		var err error

		path, err = exec.LookPath(path)
		if err != nil {
			return "", fmt.Errorf("find executable: %w", err)
		}
	}

	path, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("absolute executable path: %w", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("inspect executable: %w", err)
	}

	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("path is not an executable file: %q", path)
	}

	if err := unix.Access(path, unix.X_OK); err != nil {
		return "", fmt.Errorf("executable access %q: %w", path, err)
	}

	return path, nil
}

func (manager *Manager) prepareLog() error {
	if err := os.MkdirAll(filepath.Dir(manager.logPath()), 0o700); err != nil {
		return fmt.Errorf("create daemon log directory: %w", err)
	}

	file, err := os.OpenFile(manager.logPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon log: %w", err)
	}

	defer func() { _ = file.Close() }()

	if err := file.Chmod(0o600); err != nil {
		return fmt.Errorf("set daemon log permissions: %w", err)
	}

	return nil
}

func validateSystemdExecutable(path string) error {
	for _, character := range path {
		if character < ' ' || character == 0x7f || strings.ContainsRune("'\"\\", character) {
			return fmt.Errorf(
				"systemd cannot execute %q. Install sbxr at a plain path",
				path,
			)
		}
	}

	return nil
}

func (manager *Manager) lockMutation(ctx context.Context) (*os.File, error) {
	root := filepath.Join(manager.home, ".config", "systemd", "user", ".sbxr-locks")

	identity := manager.systemdName()
	if manager.goos == "darwin" {
		root = filepath.Join(manager.home, "Library", "LaunchAgents", ".sbxr-locks")
		identity = manager.label
	}

	if err := paths.EnsureRuntime(root); err != nil {
		return nil, fmt.Errorf("unit lock directory: %w", err)
	}

	file, err := os.OpenFile(
		filepath.Join(root, identity+".lock"),
		os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK,
		0o600,
	)
	if err != nil {
		return nil, fmt.Errorf("open unit mutation lock: %w", err)
	}

	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("inspect unit mutation lock: %w", err)
	}

	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0o777 != 0o600 || stat.Nlink != 1 ||
		int64(stat.Uid) != int64(os.Getuid()) {
		_ = file.Close()
		return nil, errors.New("unit mutation lock must be a private, user-owned regular file without hard links")
	}

	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	for {
		if err := ctx.Err(); err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("wait for unit mutation lock: %w", err)
		}

		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return file, nil
		}

		if !errors.Is(err, unix.EWOULDBLOCK) {
			_ = file.Close()
			return nil, fmt.Errorf("lock unit mutation: %w", err)
		}

		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}
