package vmstore

import (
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

	return s.editStopped(name, "edit credentials", state.AtomicWrite, func(config *vm.Config) error {
		config.Credentials = append(config.Credentials, normalized)

		return nil
	})
}

// RemoveCredential removes a host's rule from a stopped VM. An absent rule is a no-op.
func (s Store) RemoveCredential(name, host string) error {
	return s.editStopped(name, "edit credentials", state.AtomicWrite, func(config *vm.Config) error {
		config.Credentials = slices.DeleteFunc(
			config.Credentials,
			func(rule vm.Credential) bool { return rule.Host == host },
		)

		return nil
	})
}
