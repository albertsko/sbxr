// Package backupexclude creates and verifies backup-tool cache tags.
package backupexclude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	tagName = "CACHEDIR.TAG"
	tagBody = "Signature: 8a477f597d28d172789f06886806bc55d\n" +
		"# This private CA directory must be excluded from backups.\n"
)

// Exclude writes and verifies the tag honored by supported backup profiles.
func Exclude(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("exclude private CA directory from backups: %w", err)
	}

	if err := validateDirectory(path); err != nil {
		return err
	}

	tagPath := filepath.Join(path, tagName)

	fd, err := unix.Open(
		tagPath,
		unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW,
		0o600,
	)
	if errors.Is(err, syscall.EEXIST) {
		return verifyTag(tagPath)
	}

	if err != nil {
		return fmt.Errorf("create backup exclusion tag: %w", err)
	}

	file := os.NewFile(uintptr(fd), tagPath)
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("create backup exclusion tag: invalid file descriptor")
	}

	if _, err := io.WriteString(file, tagBody); err != nil {
		closeErr := file.Close()
		removeErr := os.Remove(tagPath)

		return errors.Join(
			fmt.Errorf("write backup exclusion tag: %w", err),
			closeErr,
			removeErr,
		)
	}

	if err := file.Sync(); err != nil {
		closeErr := file.Close()
		removeErr := os.Remove(tagPath)

		return errors.Join(
			fmt.Errorf("sync backup exclusion tag: %w", err),
			closeErr,
			removeErr,
		)
	}

	if err := file.Close(); err != nil {
		_ = os.Remove(tagPath)
		return fmt.Errorf("close backup exclusion tag: %w", err)
	}

	if err := syncDirectory(path); err != nil {
		return err
	}

	return verifyTag(tagPath)
}

func verifyTag(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open backup exclusion tag: %w", err)
	}

	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("open backup exclusion tag: invalid file descriptor")
	}
	defer func() {
		_ = file.Close()
	}()

	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect backup exclusion tag: %w", err)
	}

	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return errors.New("backup exclusion tag is not a private regular file")
	}

	data, err := io.ReadAll(io.LimitReader(file, int64(len(tagBody)+1)))
	if err != nil {
		return fmt.Errorf("read backup exclusion tag: %w", err)
	}

	if !bytes.Equal(data, []byte(tagBody)) {
		return errors.New("backup exclusion tag has unexpected content")
	}

	return nil
}

func validateDirectory(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("backup exclusion path must be absolute")
	}

	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect backup exclusion path: %w", err)
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("backup exclusion path is not a real directory")
	}

	return nil
}

func syncDirectory(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open backup exclusion directory for sync: %w", err)
	}
	defer func() {
		_ = file.Close()
	}()

	if err := file.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) {
		return fmt.Errorf("sync backup exclusion directory: %w", err)
	}

	return nil
}
