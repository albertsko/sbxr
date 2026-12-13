// Package runtime connects the CLI, start coordinator and per-VM processes.
package runtime

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/albertsko/sbxr/internal/host/vm"
)

type components struct {
	library, kernel, initramfs string
}

func bundled() (components, error) {
	exe, err := os.Executable()
	if err != nil {
		return components{}, fmt.Errorf("locate sbxr: %w", err)
	}

	return bundledAt(exe)
}

func bundledAt(exe string) (components, error) {
	host, err := vm.Native()
	if err != nil {
		return components{}, fmt.Errorf("select bundled components: %w", err)
	}

	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return components{}, fmt.Errorf("resolve sbxr: %w", err)
	}

	dir := filepath.Dir(resolved)
	installed := filepath.Join(filepath.Dir(dir), "libexec", "sbxr")
	// Development builds keep all three components beside the executable.
	if _, err := os.Lstat(installed); filepath.Base(dir) == "bin" && !errors.Is(err, os.ErrNotExist) {
		dir = installed
	}

	return components{
		library:   filepath.Join(dir, host.Library),
		kernel:    filepath.Join(dir, host.Kernel),
		initramfs: filepath.Join(dir, "initramfs.cpio"),
	}, nil
}

func (c components) check() error {
	var problems []error

	for _, path := range []string{c.library, c.kernel, c.initramfs} {
		info, err := os.Stat(path)
		if err != nil {
			problems = append(problems, fmt.Errorf("check bundled component: %w", err))
			continue
		}

		if !info.Mode().IsRegular() || info.Size() == 0 {
			problems = append(problems, fmt.Errorf("invalid bundled component: %s", path))
		}
	}

	return errors.Join(problems...)
}

// Unix socket names on Darwin have only 104 bytes, often shorter than TMPDIR.
func endpointDir(state string) string {
	sum := sha256.Sum256([]byte(state))

	return fmt.Sprintf("/tmp/sbxr-%d-%x", os.Getuid(), sum[:12])
}

func endpoint(dir, name string) string {
	sum := sha256.Sum256([]byte(name))

	return filepath.Join(dir, fmt.Sprintf("%x.sock", sum[:16]))
}

func ensurePrivate(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create runtime directory: %w", err)
	}

	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect runtime directory: %w", err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0o700 || int(stat.Uid) != os.Getuid() {
		return fmt.Errorf("unsafe runtime directory %s: expected private directory owned by current user", dir)
	}

	return nil
}
