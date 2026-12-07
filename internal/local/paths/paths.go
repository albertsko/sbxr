// Package paths resolves sbxr's per-user directories and validates local socket paths.
package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

const (
	darwinSocketPathBytes = 104
	linuxSocketPathBytes  = 108
)

// Dirs contains sbxr's per-user directories.
type Dirs struct {
	Config  string
	State   string
	Cache   string
	Runtime string
}

// Resolve returns sbxr's per-user directories from the current environment.
func Resolve() (Dirs, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Dirs{}, fmt.Errorf("resolve home directory: %w", err)
	}

	return ResolveEnvironment(home, os.LookupEnv)
}

// ResolveEnvironment resolves directories for an explicit home and environment on this platform.
func ResolveEnvironment(home string, lookup func(string) (string, bool)) (Dirs, error) {
	return resolve(home, runtime.GOOS, lookup)
}

// StateDir resolves the state directory alone, ignoring a relative XDG value for crash reporting.
func StateDir() (string, error) {
	if base := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(base) {
		return filepath.Join(base, "sbxr"), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}

	return filepath.Join(defaultStateHome(home), "sbxr"), nil
}

func defaultStateHome(home string) string {
	return filepath.Join(home, ".local", "state")
}

// ExpandHome expands a leading "~" path component and leaves all other text unchanged.
func ExpandHome(path, home string) (string, error) {
	switch {
	case path == "~":
		return home, nil
	case strings.HasPrefix(path, "~/"):
		return filepath.Join(home, strings.TrimPrefix(path, "~/")), nil
	case strings.HasPrefix(path, "~"):
		return "", fmt.Errorf("expand path %q: named home directories are not supported; use ~ or ~/", path)
	default:
		return path, nil
	}
}

// EnsureRuntime creates the runtime directory and verifies that it is private and user-owned.
func EnsureRuntime(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create runtime directory %s: %w", path, err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect runtime directory %s: %w", path, err)
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("runtime path %s must be a directory, not a symlink", path)
	}

	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("runtime directory %s has mode %04o; run chmod 700 %q", path, info.Mode().Perm(), path)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("inspect runtime directory %s owner: unsupported file information", path)
	}

	if int64(stat.Uid) != int64(os.Getuid()) {
		return fmt.Errorf(
			"runtime directory %s is owned by uid %d; change its owner to uid %d",
			path,
			stat.Uid,
			os.Getuid(),
		)
	}

	return nil
}

// CheckSocketPath verifies that path fits the platform's Unix socket path field, including its NUL byte.
func CheckSocketPath(path string) error {
	return checkSocketPath(runtime.GOOS, path)
}

func resolve(home, goos string, lookup func(string) (string, bool)) (Dirs, error) {
	if home == "" || !filepath.IsAbs(home) {
		return Dirs{}, fmt.Errorf("home directory must be absolute: %q", home)
	}

	config, err := xdgDir("XDG_CONFIG_HOME", filepath.Join(home, ".config"), lookup)
	if err != nil {
		return Dirs{}, err
	}

	state, err := xdgDir("XDG_STATE_HOME", defaultStateHome(home), lookup)
	if err != nil {
		return Dirs{}, err
	}

	cache, err := xdgDir("XDG_CACHE_HOME", filepath.Join(home, ".cache"), lookup)
	if err != nil {
		return Dirs{}, err
	}

	var run string

	switch goos {
	case "darwin":
		run = filepath.Join(home, ".sbxr", "run")
	case "linux":
		base, ok := lookup("XDG_RUNTIME_DIR")
		if !ok || base == "" {
			return Dirs{}, errors.New("XDG_RUNTIME_DIR is required on Linux")
		}

		if !filepath.IsAbs(base) {
			return Dirs{}, fmt.Errorf("XDG_RUNTIME_DIR must be absolute: %q", base)
		}

		run = filepath.Join(base, "sbxr")
	default:
		return Dirs{}, fmt.Errorf("unsupported operating system %q", goos)
	}

	return Dirs{
		Config:  filepath.Join(config, "sbxr"),
		State:   filepath.Join(state, "sbxr"),
		Cache:   filepath.Join(cache, "sbxr"),
		Runtime: run,
	}, nil
}

func xdgDir(name, fallback string, lookup func(string) (string, bool)) (string, error) {
	value, ok := lookup(name)
	if !ok || value == "" {
		return fallback, nil
	}

	if !filepath.IsAbs(value) {
		return "", fmt.Errorf("%s must be absolute: %q", name, value)
	}

	return value, nil
}

func checkSocketPath(goos, path string) error {
	var limit int

	switch goos {
	case "darwin":
		limit = darwinSocketPathBytes
	case "linux":
		limit = linuxSocketPathBytes
	default:
		return fmt.Errorf("cannot check Unix socket path on unsupported operating system %q", goos)
	}

	used := len([]byte(path)) + 1
	if used > limit {
		return fmt.Errorf(
			"unix socket path uses %d bytes including NUL, but %s permits %d; shorten the sbxr runtime path",
			used,
			goos,
			limit,
		)
	}

	return nil
}

// ValidateVMName requires a single DNS label suitable for a VM name and hostname.
func ValidateVMName(name string) error {
	if len(name) < 1 || len(name) > 63 {
		return errors.New("VM name must contain 1-63 lowercase letters, digits or internal hyphens")
	}

	for i, c := range []byte(name) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			continue
		}

		if c == '-' && i > 0 && i < len(name)-1 {
			continue
		}

		return errors.New("VM name must contain 1-63 lowercase letters, digits or internal hyphens")
	}

	return nil
}
