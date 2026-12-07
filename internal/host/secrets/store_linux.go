package secrets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/albertsko/sbxr/internal/vm"
	"golang.org/x/sys/unix"
)

type backend struct{}

func (store *Store) prepare() error {
	fd := int(store.directory.Fd())
	if err := unix.Mkdirat(fd, "secrets", 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return errStorage
	}

	child, err := unix.Openat(fd, "secrets", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errStorage
	}

	directory := os.NewFile(uintptr(child), filepath.Join(store.directory.Name(), "secrets"))
	if err := checkFile(directory, true); err != nil {
		_ = directory.Close()
		return err
	}

	_ = store.directory.Close()
	store.directory = directory

	return nil
}

func (store *Store) read(_ context.Context, name string) ([]byte, error) {
	return readPrivate(store.directory, name, maxValueBytes)
}

func (store *Store) set(_ context.Context, name string, value []byte) error {
	return writePrivate(store.directory, name, value)
}

func (store *Store) remove(_ context.Context, name string) error {
	return removePrivate(store.directory, name)
}

func (store *Store) names() ([]string, error) {
	entries, err := directoryEntries(store.directory)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			continue
		}

		if err := vm.ValidateSecretName(entry.Name()); err != nil {
			return nil, errStorage
		}

		file, err := openPrivate(store.directory, entry.Name(), unix.O_RDONLY)
		if errors.Is(err, errMissing) {
			continue
		}

		if err != nil {
			return nil, err
		}

		_ = file.Close()

		names = append(names, entry.Name())
	}

	slices.Sort(names)

	return names, nil
}

func removePrivate(directory *os.File, name string) error {
	if err := checkTarget(directory, name); err != nil {
		return err
	}

	err := unix.Unlinkat(int(directory.Fd()), name, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}

	if err != nil {
		return errStorage
	}

	if err := directory.Sync(); err != nil {
		return errStorage
	}

	return nil
}

func directoryEntries(directory *os.File) ([]os.DirEntry, error) {
	// A new open description avoids sharing a directory cursor between Names calls.
	fd, err := unix.Openat(int(directory.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errStorage
	}

	file := os.NewFile(uintptr(fd), strconv.Itoa(fd))
	defer func() { _ = file.Close() }()

	entries, err := file.ReadDir(-1)
	if err != nil {
		return nil, errStorage
	}

	return entries, nil
}
