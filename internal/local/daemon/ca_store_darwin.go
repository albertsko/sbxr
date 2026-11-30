//go:build darwin

package daemon

import (
	"context"
	"fmt"

	"github.com/albertsko/sbxr/internal/platform/darwin/backupexclude"
	"github.com/albertsko/sbxr/internal/platform/darwin/secretstore"
)

func openPlatformSecretStore(ctx context.Context) (secretStore, error) {
	store, err := secretstore.Open(ctx, secretstore.Options{
		Namespace:    caSecretNamespace,
		KeychainPath: "",
		Timeout:      0,
	})
	if err != nil {
		return nil, fmt.Errorf("open macOS CA secret store: %w", err)
	}

	return store, nil
}

func excludePrivateCA(ctx context.Context, path string) error {
	if err := backupexclude.Exclude(ctx, path); err != nil {
		return fmt.Errorf("exclude private CA directory from backups: %w", err)
	}

	return nil
}
