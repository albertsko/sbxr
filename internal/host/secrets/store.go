// Package secrets stores named host credentials.
package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/albertsko/sbxr/internal/vm"
)

// MaxValueBytes is the largest supported secret value.
const MaxValueBytes = 16384

var (
	errInvalidValue = errors.New("secret value must contain 1-16384 bytes without control bytes")
	errStorage      = errors.New("secret storage is unavailable or unsafe")
	errMissing      = errors.New("secret is missing")
	errClosed       = errors.New("secret store is closed")
)

// Store holds a pinned private directory and the platform's secret backend.
type Store struct {
	mu        sync.RWMutex
	directory *os.File
	backend   backend
	closed    bool
}

// Open opens private storage under state. It does not read secret values.
func Open(ctx context.Context, state string) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("open secret store: %w", err)
	}

	directory, err := openDirectory(state)
	if err != nil {
		return nil, err
	}

	store := &Store{mu: sync.RWMutex{}, directory: directory, backend: backend{}, closed: false}
	if err := store.prepare(); err != nil {
		_ = directory.Close()
		return nil, err
	}

	return store, nil
}

// Read fetches and validates the current value without caching it.
func (store *Store) Read(ctx context.Context, name string) ([]byte, error) {
	if err := vm.ValidateSecretName(name); err != nil {
		return nil, fmt.Errorf("secret name: %w", err)
	}

	store.mu.RLock()
	defer store.mu.RUnlock()

	if err := store.ready(ctx); err != nil {
		return nil, err
	}

	value, err := store.read(ctx, name)
	if err != nil {
		return nil, err
	}

	if err := ValidateValue(value); err != nil {
		return nil, err
	}

	return value, nil
}

// Set replaces a named value.
func (store *Store) Set(ctx context.Context, name string, value []byte) error {
	if err := vm.ValidateSecretName(name); err != nil {
		return fmt.Errorf("secret name: %w", err)
	}

	if err := ValidateValue(value); err != nil {
		return err
	}

	store.mu.RLock()
	defer store.mu.RUnlock()

	if err := store.ready(ctx); err != nil {
		return err
	}

	return store.mutate(ctx, name, value)
}

// Names returns sorted names without reading any value.
func (store *Store) Names(ctx context.Context) ([]string, error) {
	store.mu.RLock()
	defer store.mu.RUnlock()

	if err := store.ready(ctx); err != nil {
		return nil, err
	}

	return store.names()
}

// Remove removes a name. Missing names are accepted.
func (store *Store) Remove(ctx context.Context, name string) error {
	if err := vm.ValidateSecretName(name); err != nil {
		return fmt.Errorf("secret name: %w", err)
	}

	store.mu.RLock()
	defer store.mu.RUnlock()

	if err := store.ready(ctx); err != nil {
		return err
	}

	return store.mutate(ctx, name, nil)
}

// Close releases the pinned directory and prevents further operations.
func (store *Store) Close() error {
	store.mu.Lock()
	defer store.mu.Unlock()

	if store.closed {
		return nil
	}

	store.closed = true
	if err := store.directory.Close(); err != nil {
		return errStorage
	}

	return nil
}

func (store *Store) ready(ctx context.Context) error {
	if store.closed {
		return errClosed
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("secret store: %w", err)
	}

	return nil
}

// ValidateValue checks the shared storage and CLI value contract.
func ValidateValue(value []byte) error {
	if len(value) == 0 || len(value) > MaxValueBytes {
		return errInvalidValue
	}

	for _, b := range value {
		if b < 0x20 || b == 0x7f {
			return errInvalidValue
		}
	}

	return nil
}
