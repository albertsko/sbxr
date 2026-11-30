//go:build linux

package daemon

import (
	"context"
	"errors"

	"github.com/albertsko/sbxr/internal/host/creds"
	"github.com/albertsko/sbxr/internal/platform/linux/secretstore"
)

func readPlatformCredential(ctx context.Context, _ string, service, account string) ([]byte, error) {
	store, err := openPlatformSecretStore(ctx)
	if err != nil {
		return nil, mapLinuxCredentialError(err)
	}
	defer func() { _ = store.Close() }()

	value, err := store.Read(ctx, service, account)
	if err != nil {
		return nil, mapLinuxCredentialError(err)
	}

	return value, nil
}

func mapLinuxCredentialError(err error) error {
	if failure, ok := errors.AsType[*secretstore.Failure](err); ok {
		return &creds.Failure{Code: failure.Code}
	}

	return err
}
