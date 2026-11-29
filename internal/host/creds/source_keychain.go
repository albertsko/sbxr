package creds

import (
	"context"
	"errors"
)

type keychainRead func(context.Context, string, string, string) ([]byte, error)

type keychainSource struct {
	keychain string
	service  string
	account  string
	read     keychainRead
}

// NewKeychainSource returns a source backed by an injected no-UI native read operation.
func NewKeychainSource(
	keychain string,
	service string,
	account string,
	read func(context.Context, string, string, string) ([]byte, error),
) (Source, error) {
	if service == "" || account == "" || read == nil {
		return nil, errors.New("credential keychain service, account, and reader are required")
	}

	return &keychainSource{
		keychain: keychain,
		service:  service,
		account:  account,
		read:     read,
	}, nil
}

func (s *keychainSource) Resolve(ctx context.Context) ([]byte, error) {
	value, err := s.read(ctx, s.keychain, s.service, s.account)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, newFailure(codeTimeout)
		}

		return nil, sourceFailure(err)
	}

	return value, nil
}
