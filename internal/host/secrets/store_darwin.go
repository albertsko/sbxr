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
	file, err := openPrivate(store.directory, "secrets.lock", unix.O_RDWR|unix.O_CREAT)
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

func (store *Store) set(ctx context.Context, name string, value []byte) error {
	lock, err := store.lock()
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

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

	if err := native.Create(ctx, namespace, name, value); err != nil {
		return errors.New("cannot create Keychain secret after deletion; previous value was not restored")
	}

	if !slices.Contains(names, name) {
		names = append(names, name)
	}

	return store.writeIndex(names)
}

func (store *Store) remove(ctx context.Context, name string) error {
	lock, err := store.lock()
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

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
