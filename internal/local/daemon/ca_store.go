package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/albertsko/sbxr/internal/host/ca"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/state"
)

const caSecretNamespace = "dev.sbxr.ca" // #nosec G101 -- This is a key namespace, not a secret.

type secretStore interface {
	Read(context.Context, string, string) ([]byte, error)
	Create(context.Context, string, string, []byte) error
	Delete(context.Context, string, string) error
	Check(context.Context, string, string) error
	Close() error
}

type nativeCAStore struct{}

func (nativeCAStore) Create(ctx context.Context, hostID string, generation uint64, key []byte) error {
	store, err := openPlatformSecretStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	if err := store.Create(ctx, caService(hostID), caAccount(generation), key); err != nil {
		return fmt.Errorf("create native CA key: %w", err)
	}

	return nil
}

func (nativeCAStore) Read(ctx context.Context, hostID string, generation uint64) ([]byte, error) {
	store, err := openPlatformSecretStore(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = store.Close() }()

	key, err := store.Read(ctx, caService(hostID), caAccount(generation))
	if err != nil {
		return nil, fmt.Errorf("read native CA key: %w", err)
	}

	return key, nil
}

func (nativeCAStore) Delete(ctx context.Context, hostID string, generation uint64) error {
	store, err := openPlatformSecretStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	if err := store.Delete(ctx, caService(hostID), caAccount(generation)); err != nil {
		return fmt.Errorf("delete native CA key: %w", err)
	}

	return nil
}

func (nativeCAStore) Check(ctx context.Context, hostID string, generation uint64) error {
	store, err := openPlatformSecretStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	if err := store.Check(ctx, caService(hostID), caAccount(generation)); err != nil {
		return fmt.Errorf("check native CA key: %w", err)
	}

	return nil
}

func caService(hostID string) string {
	return caSecretNamespace + "." + hostID
}

func caAccount(generation uint64) string {
	return "generation-" + strconv.FormatUint(generation, 10)
}

func newCAManager(paths state.Paths, hostID string) (*ca.Manager, error) {
	privateDir := filepath.Join(paths.CADirectory, "private")

	fileStore, err := ca.NewFileStore(privateDir, excludePrivateCA)
	if err != nil {
		return nil, fmt.Errorf("configure CA file store: %w", err)
	}

	manager, err := ca.New(ca.Options{
		HostID:    hostID,
		StateDir:  filepath.Join(paths.CADirectory, "lifecycle"),
		PublicDir: filepath.Join(paths.CADirectory, "public"),
		Stores: map[string]ca.KeyStore{
			string(config.CAKeyStoreFile):     fileStore,
			string(config.CAKeyStoreKeychain): nativeCAStore{},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("configure CA manager: %w", err)
	}

	return manager, nil
}
