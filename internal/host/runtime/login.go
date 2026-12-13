package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/albertsko/sbxr/internal/host/daemon"
)

func (m manager) login(ctx context.Context) error {
	names, err := m.store.List()
	if err != nil {
		return fmt.Errorf("list VMs for login: %w", err)
	}

	var workers sync.WaitGroup

	limit := make(chan struct{}, 4)
	results := make([]error, len(names))

	for i, name := range names {
		limit <- struct{}{}

		workers.Go(func() {
			defer func() { <-limit }()

			results[i] = m.autostart(ctx, name)
		})
	}

	workers.Wait()

	return errors.Join(results...)
}

func (m manager) autostart(ctx context.Context, name string) error {
	_, settings, err := m.store.Load(name)
	if err != nil {
		return fmt.Errorf("read login settings for %s: %w", name, err)
	}

	if !settings.Autostart {
		return nil
	}

	running, err := m.store.Running(name)
	if err != nil {
		return fmt.Errorf("inspect %s at login: %w", name, err)
	}

	if running {
		return nil
	}

	if err := daemon.Start(ctx, m.dir, name); err != nil {
		return fmt.Errorf("autostart %s: %w", name, err)
	}

	return nil
}
