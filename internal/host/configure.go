package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/albertsko/sbxr/internal/protocol"
)

func (m *machine) configure(update protocol.Params) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.worker != nil || m.active != 0 {
		return errors.New("stop the host before changing resources or shares")
	}

	next := m.params
	if update.CPUs != 0 {
		next.CPUs = update.CPUs
	}

	if update.Memory != 0 {
		next.Memory = update.Memory
	}

	if update.IdleSeconds != 0 {
		next.IdleSeconds = update.IdleSeconds
	}

	if update.ReplaceShares {
		next.Shares = update.Shares
	}

	if err := validate(next); err != nil {
		return err
	}

	if err := checkShares(next.Shares, m.paths.State); err != nil {
		return err
	}

	b, err := json.Marshal(next)
	if err != nil {
		return fmt.Errorf("encode host settings: %w", err)
	}

	dir := filepath.Join(m.paths.State, next.Name)
	if err := os.WriteFile(filepath.Join(dir, "host.next"), b, 0o600); err != nil {
		return fmt.Errorf("save host settings: %w", err)
	}

	if err := os.Rename(filepath.Join(dir, "host.next"), filepath.Join(dir, "host.json")); err != nil {
		return fmt.Errorf("install host settings: %w", err)
	}

	m.params = next

	return nil
}
