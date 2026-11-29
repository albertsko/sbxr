//go:build darwin

package daemon

import (
	"context"
	"errors"

	"github.com/albertsko/sbxr/internal/host/creds"
	"github.com/albertsko/sbxr/internal/platform/darwin/secretstore"
)

const credentialReasonUnavailable = "unavailable"

func readPlatformCredential(ctx context.Context, keychain, service, account string) ([]byte, error) {
	if keychain == "" {
		return nil, &creds.Failure{Code: credentialReasonUnavailable}
	}

	store, err := secretstore.Open(ctx, secretstore.Options{
		Namespace:    caSecretNamespace,
		KeychainPath: keychain,
		Timeout:      0,
	})
	if err != nil {
		return nil, mapDarwinCredentialError(err)
	}
	defer func() { _ = store.Close() }()

	value, err := store.Read(ctx, service, account)
	if err != nil {
		return nil, mapDarwinCredentialError(err)
	}

	return value, nil
}

func mapDarwinCredentialError(err error) error {
	if failure, ok := errors.AsType[*secretstore.Failure](err); ok {
		return &creds.Failure{Code: failure.Code}
	}

	return err
}
