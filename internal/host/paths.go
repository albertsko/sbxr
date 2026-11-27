// Package host manages the per-user daemon and its host VMs.
package host

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// Paths contains physical-host paths used by the CLI and the daemon.
type Paths struct {
	State string
	Run   string
	Bin   string
}

// Locate resolves user-owned runtime paths independently of the working directory.
func Locate() (Paths, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return Paths{}, fmt.Errorf("locate user configuration: %w", err)
	}

	exe, err := os.Executable()
	if err != nil {
		return Paths{}, fmt.Errorf("locate executable: %w", err)
	}

	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve executable: %w", err)
	}

	p := Paths{State: filepath.Join(config, "sbxr", "hosts"), Run: "/tmp/sbxr-" + strconv.Itoa(os.Getuid()), Bin: filepath.Dir(exe)}

	if dir := os.Getenv("SBXR_HOME"); dir != "" {
		if !filepath.IsAbs(dir) {
			return Paths{}, fmt.Errorf("SBXR_HOME must be absolute")
		}

		if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // The user selects the private state directory, validated for type, ownership and permissions.
			return Paths{}, fmt.Errorf("create sbxr home: %w", err)
		}

		info, err := os.Lstat(dir) //nolint:gosec // The user selects the private state directory, validated for type, ownership and permissions.
		if err != nil {
			return Paths{}, fmt.Errorf("inspect sbxr home: %w", err)
		}

		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() || info.Mode().Perm() != 0o700 || int64(st.Uid) != int64(os.Getuid()) {
			return Paths{}, fmt.Errorf("SBXR_HOME must be a private directory owned by the current user")
		}

		p.State, p.Run = filepath.Join(dir, "hosts"), filepath.Join(dir, "run")
	}

	if err := os.Mkdir(p.Run, 0o700); err != nil && !os.IsExist(err) { //nolint:gosec // The user selects the private state directory, validated for type, ownership and permissions.
		return Paths{}, fmt.Errorf("create socket directory: %w", err)
	}

	info, err := os.Lstat(p.Run) //nolint:gosec // The user selects the private state directory, validated for type, ownership and permissions.
	if err != nil {
		return Paths{}, fmt.Errorf("inspect socket directory: %w", err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0o700 || int64(stat.Uid) != int64(os.Getuid()) {
		return Paths{}, fmt.Errorf("unsafe socket directory %s", p.Run)
	}

	return p, nil
}

// Control returns the per-user JSON-RPC socket.
func (p Paths) Control() string { return filepath.Join(p.Run, "control.sock") }
