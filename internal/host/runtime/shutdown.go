package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host/daemon"
	"github.com/albertsko/sbxr/internal/proto"
)

func (m manager) coordinateStarts(ctx context.Context) error {
	shutdown, stop := signal.NotifyContext(ctx, syscall.SIGTERM)
	defer stop()

	if err := daemon.Serve(shutdown, m.dir, m.start, m.active, m.shutdown); err != nil {
		return fmt.Errorf("coordinate starts: %w", err)
	}

	return nil
}

func (m manager) shutdown(ctx context.Context) error {
	names, err := m.store.List()
	if err != nil {
		return fmt.Errorf("list VMs for shutdown: %w", err)
	}

	var workers sync.WaitGroup

	results := make([]error, len(names))
	for i, name := range names {
		workers.Go(func() {
			running, err := m.store.Running(name)
			if err != nil {
				results[i] = fmt.Errorf("inspect %s at shutdown: %w", name, err)
				return
			}

			if running {
				results[i] = m.stopOwner(ctx, name)
			}
		})
	}

	workers.Wait()

	return errors.Join(results...)
}

func (m manager) stopOwner(ctx context.Context, name string) error {
	grace, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	_, err := m.live(grace, proto.OpStop, []string{name}, nil, io.Discard, io.Discard)
	if !errors.Is(grace.Err(), context.DeadlineExceeded) {
		return err
	}

	_, err = m.live(ctx, proto.OpStop, []string{name, "--force"}, nil, io.Discard, io.Discard)

	return err
}
