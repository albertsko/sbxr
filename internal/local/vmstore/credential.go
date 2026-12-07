package vmstore

import (
	"errors"
	"fmt"
	"slices"

	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/vm"
)

// AddCredential adds a rule to a stopped VM without resolving its secret.
func (s Store) AddCredential(name string, rule vm.Credential) error {
	normalized, err := rule.Normalized()
	if err != nil {
		return fmt.Errorf("normalize credential: %w", err)
	}

	return s.editCredentials(name, func(config *vm.Config) error {
		for _, existing := range config.Credentials {
			if existing.Host == normalized.Host {
				return errors.New("duplicate credential host")
			}
		}

		config.Credentials = append(config.Credentials, normalized)

		return nil
	})
}

// RemoveCredential removes a host's rule from a stopped VM. An absent rule is a no-op.
func (s Store) RemoveCredential(name, host string) error {
	return s.editCredentials(name, func(config *vm.Config) error {
		config.Credentials = slices.DeleteFunc(
			config.Credentials,
			func(rule vm.Credential) bool { return rule.Host == host },
		)

		return nil
	})
}

func (s Store) editCredentials(name string, edit func(*vm.Config) error) error {
	lock, err := s.Lock(name)
	if errors.Is(err, ErrBusy) {
		return fmt.Errorf("edit credentials: %w; stop it first", err)
	}

	if err != nil {
		return err
	}

	defer func() { _ = lock.Close() }()

	config, err := s.Read(name)
	if err != nil {
		return err
	}

	if err := edit(&config); err != nil {
		return err
	}

	return s.saveConfig(name, config, state.AtomicWrite)
}
