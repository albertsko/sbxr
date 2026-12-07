// Package state provides private directories and durable atomic file writes.
package state

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func ensurePrivateDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create private directory %s: %w", path, err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect private directory %s: %w", path, err)
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("path must be a directory, not a symlink")
	}

	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("directory %s has mode %04o, want 0700", path, info.Mode().Perm())
	}

	return nil
}

// ErrDurability means the replacement is visible but its directory sync failed.
var ErrDurability = errors.New("state replacement durability uncertain")

// AtomicWrite replaces a file with synced contents and syncs its parent directory.
func AtomicWrite(path string, data []byte) error {
	return atomicWrite(path, data, SyncDirectory)
}

func atomicWrite(path string, data []byte, syncDir func(string) error) error {
	dir := filepath.Dir(path)

	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary state file: %w", err)
	}

	tempPath := temp.Name()
	removeTemp := true

	defer func() {
		if removeTemp {
			_ = os.Remove(tempPath)
		}
	}()

	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set temporary state file mode: %w", err)
	}

	if err := writeFull(temp, data); err != nil {
		_ = temp.Close()
		return err
	}

	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("sync temporary state file: %w", err)
	}

	if err := temp.Close(); err != nil {
		return fmt.Errorf("close temporary state file: %w", err)
	}

	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("replace state file: %w", err)
	}

	removeTemp = false

	if err := syncDir(dir); err != nil {
		return fmt.Errorf("%w: sync state directory: %w", ErrDurability, err)
	}

	return nil
}

func writeFull(writer io.Writer, data []byte) error {
	for len(data) != 0 {
		written, err := writer.Write(data)
		if err != nil {
			return fmt.Errorf("write state file: %w", err)
		}

		if written <= 0 || written > len(data) {
			return io.ErrShortWrite
		}

		data = data[written:]
	}

	return nil
}

// SyncDirectory persists changes to directory entries.
func SyncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open directory for sync: %w", err)
	}

	syncErr := dir.Sync()
	closeErr := dir.Close()

	return errors.Join(syncErr, closeErr)
}
