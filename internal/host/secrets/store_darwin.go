package secrets

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"slices"

	"github.com/albertsko/sbxr/internal/platform/darwin/secretstore"
	"github.com/albertsko/sbxr/internal/vm"
	"golang.org/x/sys/unix"
)

const namespace = "dev.sbxr.secrets"

type backend struct {
	native *secretstore.Store
}

func (*Store) prepare() error { return nil }

func (store *Store) provider(ctx context.Context) (*secretstore.Store, func(), error) {
	if store.backend.native != nil {
		return store.backend.native, func() {}, nil
	}

	native, err := secretstore.Open(ctx, secretstore.Options{Namespace: namespace, KeychainPath: "", Timeout: 0})
	if err != nil {
		return nil, nil, errors.New("cannot open Keychain provider")
	}

	return native, func() { _ = native.Close() }, nil
}

func (store *Store) read(ctx context.Context, name string) ([]byte, error) {
	native, closeProvider, err := store.provider(ctx)
	if err != nil {
		return nil, err
	}
	defer closeProvider()

	value, err := native.Read(ctx, namespace, name)
	if err != nil {
		return nil, errors.New("cannot read Keychain secret")
	}

	return value, nil
}

func (store *Store) lock() (*os.File, error) {
	file, err := store.openLock()
	if err != nil {
		return nil, err
	}

	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()

		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errors.New("secret store is busy; retry after the current operation")
		}

		return nil, errStorage
	}

	return file, nil
}

// openLock repairs permissions on checked, user-owned lock files.
func (store *Store) openLock() (*os.File, error) {
	const name = "secrets.lock"

	fd, err := unix.Openat(int(store.directory.Fd()), name,
		unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if errors.Is(err, unix.EEXIST) {
		var stat unix.Stat_t

		dirfd := int(store.directory.Fd())
		if unix.Fstatat(dirfd, name, &stat, unix.AT_SYMLINK_NOFOLLOW) != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG ||
			int64(stat.Uid) != int64(os.Getuid()) || stat.Nlink != 1 {
			return nil, errStorage
		}

		// The private 0700 directory excludes other users.
		// Same-user processes can replace this file, so the stat/chmod race is not a privilege boundary.
		if unix.Fchmodat(dirfd, name, 0o600, unix.AT_SYMLINK_NOFOLLOW) != nil {
			return nil, errStorage
		}

		return openPrivate(store.directory, name, unix.O_RDWR)
	}

	if err != nil {
		return nil, errStorage
	}

	file := os.NewFile(uintptr(fd), name)

	ready := false
	defer func() {
		if !ready {
			_ = file.Close()
			_ = unix.Unlinkat(int(store.directory.Fd()), name, 0)
		}
	}()

	if err := file.Chmod(0o600); err != nil {
		return nil, errStorage
	}

	if err := checkFile(file, false); err != nil {
		return nil, err
	}

	ready = true

	return file, nil
}

func (store *Store) mutate(ctx context.Context, name string, value []byte) error {
	lock, err := store.lock()
	if err != nil {
		return err
	}
	defer releaseLock(lock)

	names, err := store.names()
	if err != nil {
		return err
	}

	native, closeProvider, err := store.provider(ctx)
	if err != nil {
		return err
	}
	defer closeProvider()

	if err := deleteItem(ctx, native, name); err != nil {
		return err
	}

	names = slices.DeleteFunc(names, func(item string) bool { return item == name })

	if value != nil {
		if err := native.Create(ctx, namespace, name, value); err != nil {
			return errors.New("cannot create Keychain secret after deletion; previous value was not restored")
		}

		names = append(names, name)
	}

	return store.writeIndex(names)
}

func deleteItem(ctx context.Context, native *secretstore.Store, name string) error {
	err := native.Delete(ctx, namespace, name)
	if err == nil {
		return nil
	}

	if failure, ok := errors.AsType[*secretstore.Failure](err); ok && failure.ReasonCode() == "missing" {
		return nil
	}

	return errors.New("cannot delete Keychain secret")
}

func (store *Store) names() ([]string, error) {
	// v2 cannot discover unlisted items after a crash between Keychain mutation and index persistence.
	file, err := openPrivate(store.directory, "secrets.json", unix.O_RDONLY)
	if errors.Is(err, errMissing) {
		return []string{}, nil
	}

	if err != nil {
		return nil, err
	}

	defer func() { _ = file.Close() }()

	var names []string
	if err := json.UnmarshalRead(file, &names); err != nil || names == nil {
		return nil, errStorage
	}

	slices.Sort(names)

	for i, name := range names {
		if err := vm.ValidateSecretName(name); err != nil {
			return nil, errStorage
		}

		if i > 0 && names[i-1] == name {
			return nil, errStorage
		}
	}

	return names, nil
}

func (store *Store) writeIndex(names []string) error {
	slices.Sort(names)

	data, err := json.Marshal(names)
	if err == nil {
		err = writePrivate(store.directory, "secrets.json", data)
	}

	if err != nil {
		return errors.New(
			"the Keychain mutation succeeded but names index persistence failed; retry the operation to repair it",
		)
	}

	return nil
}

func releaseLock(file *os.File) {
	// A concurrent fork can inherit the descriptor until exec; closing the parent's copy alone does not release it.
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
	_ = file.Close()
}
