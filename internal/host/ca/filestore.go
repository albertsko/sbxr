package ca

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const maxPrivateKeyBytes = 64 << 10

type fileStore struct {
	dir string
	uid uint32
}

// NewFileStore creates a checked private key directory and excludes it from backups.
func NewFileStore(
	dir string,
	exclude func(context.Context, string) error,
) (KeyStore, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("CA file-store directory must be absolute")
	}

	if exclude == nil {
		return nil, errors.New("CA file-store backup exclusion is nil")
	}

	created, err := ensurePrivateDirectory(dir)
	if err != nil {
		return nil, err
	}

	removeCreated := created
	defer func() {
		if removeCreated {
			_ = os.Remove(dir)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := exclude(ctx, dir); err != nil {
		return nil, fmt.Errorf("exclude CA file store from backups: %w", err)
	}

	if err := checkPrivateDirectory(dir); err != nil {
		return nil, err
	}

	removeCreated = false

	return &fileStore{dir: dir, uid: effectiveUID()}, nil
}

func (store *fileStore) Create(
	ctx context.Context,
	hostID string,
	generation uint64,
	key []byte,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("create CA key: %w", err)
	}

	if len(key) == 0 || len(key) > maxPrivateKeyBytes {
		return errors.New("CA key size is invalid")
	}

	path, err := store.path(hostID, generation)
	if err != nil {
		return err
	}

	if err := checkPrivateDirectory(store.dir); err != nil {
		return err
	}

	fd, err := unix.Open(
		path,
		unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW,
		0o600,
	)
	if err != nil {
		return fmt.Errorf("create CA key generation %d: %w", generation, err)
	}

	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("create CA key: invalid file descriptor")
	}

	removeKey := true
	defer func() {
		if removeKey {
			_ = os.Remove(path)
		}
	}()

	if err := writeAll(file, key); err != nil {
		closeErr := file.Close()
		return errors.Join(fmt.Errorf("write CA key: %w", err), closeErr)
	}

	if err := file.Sync(); err != nil {
		closeErr := file.Close()
		return errors.Join(fmt.Errorf("sync CA key: %w", err), closeErr)
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("close CA key: %w", err)
	}

	if err := syncDirectory(store.dir); err != nil {
		return err
	}

	removeKey = false

	return nil
}

func (store *fileStore) Read(
	ctx context.Context,
	hostID string,
	generation uint64,
) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read CA key: %w", err)
	}

	path, err := store.path(hostID, generation)
	if err != nil {
		return nil, err
	}

	if err := checkPrivateDirectory(store.dir); err != nil {
		return nil, err
	}

	file, err := store.openChecked(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = file.Close()
	}()

	key, err := io.ReadAll(io.LimitReader(file, maxPrivateKeyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read CA key generation %d: %w", generation, err)
	}

	if len(key) == 0 || len(key) > maxPrivateKeyBytes {
		clear(key)
		return nil, errors.New("stored CA key size is invalid")
	}

	return key, nil
}

func (store *fileStore) Delete(
	ctx context.Context,
	hostID string,
	generation uint64,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("delete CA key: %w", err)
	}

	path, err := store.path(hostID, generation)
	if err != nil {
		return err
	}

	if err := checkPrivateDirectory(store.dir); err != nil {
		return err
	}

	file, err := store.openChecked(path)
	if err != nil {
		return err
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("close checked CA key: %w", err)
	}

	if err := os.Remove(path); err != nil {
		return fmt.Errorf("delete CA key generation %d: %w", generation, err)
	}

	return syncDirectory(store.dir)
}

func (store *fileStore) Check(
	ctx context.Context,
	hostID string,
	generation uint64,
) error {
	key, err := store.Read(ctx, hostID, generation)
	clear(key)

	return err
}

func (store *fileStore) path(hostID string, generation uint64) (string, error) {
	if err := validateHostID(hostID); err != nil {
		return "", err
	}

	if generation == 0 {
		return "", errors.New("CA generation must be positive")
	}

	name := hostID + "." + strconv.FormatUint(generation, 10) + ".key"

	return filepath.Join(store.dir, name), nil
}

func (store *fileStore) openChecked(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open CA key: %w", err)
	}

	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = unix.Close(fd)
		return nil, errors.New("open CA key: invalid file descriptor")
	}

	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("inspect CA key: %w", err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		_ = file.Close()
		return nil, errors.New("inspect CA key ownership")
	}

	if !info.Mode().IsRegular() ||
		info.Mode().Perm() != 0o600 ||
		stat.Uid != store.uid ||
		stat.Nlink != 1 {
		_ = file.Close()
		return nil, errors.New("CA key is not an owned 0600 regular file")
	}

	return file, nil
}

func ensurePrivateDirectory(path string) (bool, error) {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return false, checkPrivateDirectory(path)
	case !errors.Is(err, os.ErrNotExist):
		return false, fmt.Errorf("inspect CA file-store directory: %w", err)
	}

	if err := os.MkdirAll(path, 0o700); err != nil {
		return false, fmt.Errorf("create CA file-store directory: %w", err)
	}

	return true, checkPrivateDirectory(path)
}

func checkPrivateDirectory(path string) error {
	leaf, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect CA file-store directory: %w", err)
	}

	if !leaf.IsDir() || leaf.Mode()&os.ModeSymlink != 0 {
		return errors.New("CA file-store path is not a real directory")
	}

	clean, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("resolve CA file-store directory: %w", err)
	}

	clean = filepath.Clean(clean)
	volume := filepath.VolumeName(clean)
	rest := strings.TrimPrefix(clean, volume)
	parts := strings.FieldsFunc(rest, func(character rune) bool {
		return character == filepath.Separator
	})

	current := volume + string(filepath.Separator)
	for index, part := range parts {
		current = filepath.Join(current, part)

		info, err := os.Lstat(current)
		if err != nil {
			return fmt.Errorf("inspect CA path component: %w", err)
		}

		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("CA path component is not a real directory")
		}

		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return errors.New("inspect CA path component ownership")
		}

		if stat.Uid != 0 && stat.Uid != effectiveUID() {
			return errors.New("CA path component has an untrusted owner")
		}

		if info.Mode().Perm()&0o022 != 0 &&
			(stat.Uid != 0 || info.Mode()&os.ModeSticky == 0) {
			return errors.New("CA path component permits untrusted replacement")
		}

		if index == len(parts)-1 &&
			(stat.Uid != effectiveUID() || info.Mode().Perm() != 0o700) {
			return errors.New("CA file-store directory is not owned mode 0700")
		}
	}

	return nil
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := writer.Write(data)
		if err != nil {
			return fmt.Errorf("write bytes: %w", err)
		}

		if written <= 0 || written > len(data) {
			return io.ErrShortWrite
		}

		data = data[written:]
	}

	return nil
}

func effectiveUID() uint32 {
	return uint32(os.Geteuid()) //nolint:gosec // Darwin and Linux user IDs are nonnegative uint32 values.
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open CA directory for sync: %w", err)
	}
	defer func() {
		_ = directory.Close()
	}()

	if err := directory.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) {
		return fmt.Errorf("sync CA directory: %w", err)
	}

	return nil
}

func equalKey(left []byte, right []byte) bool {
	return bytes.Equal(left, right)
}
