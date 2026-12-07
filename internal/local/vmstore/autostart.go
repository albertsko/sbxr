package vmstore

import (
	"errors"
	"fmt"

	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/vm"
)

// SetAutostart saves a stopped VM's autostart preference. It never starts or stops the VM.
func (s Store) SetAutostart(name string, enabled bool) error {
	return s.editStopped(name, "set autostart", state.AtomicWrite, func(config *vm.Config) {
		config.Autostart = enabled
	})
}

// editStopped applies edit to the latest config while holding the VM lock, so a running VM is refused.
func (s Store) editStopped(name, action string, write func(string, []byte) error, edit func(*vm.Config)) error {
	lock, err := s.Lock(name)
	if errors.Is(err, ErrBusy) {
		return fmt.Errorf("%s: %w; stop it first", action, err)
	}

	if err != nil {
		return err
	}

	defer func() { _ = lock.Close() }()

	config, err := s.Read(name)
	if err != nil {
		return err
	}

	edit(&config)

	return s.saveConfig(name, config, write)
}
