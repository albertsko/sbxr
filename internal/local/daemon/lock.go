package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/vmstore"
)

func lockDaemon(root string) (*os.File, error) {
	if err := paths.EnsureRuntime(root); err != nil {
		return nil, fmt.Errorf("daemon runtime: %w", err)
	}

	file, err := os.OpenFile(
		filepath.Join(root, "daemon.lock"),
		os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK,
		0o600,
	)
	if err != nil {
		return nil, fmt.Errorf("open daemon lock: %w", err)
	}

	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("inspect daemon lock: %w", err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || !ok || stat.Nlink != 1 ||
		int64(stat.Uid) != int64(os.Getuid()) {
		_ = file.Close()
		return nil, errors.New("daemon lock must be a private, user-owned regular file without hard links")
	}

	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()

		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("daemon: %w", vmstore.ErrBusy)
		}

		return nil, fmt.Errorf("lock daemon: %w", err)
	}

	return file, nil
}
