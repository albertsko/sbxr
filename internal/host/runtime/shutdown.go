package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host/daemon"
	"github.com/albertsko/sbxr/internal/proto"
)

const shutdownGrace = 15 * time.Second

// systemd signals the entire service cgroup, including owners in new sessions.
// The control listener queues a stop during boot until the supervisor is ready.
func watchOwnerShutdown(ctx context.Context, path string) func() {
	shutdown, stop := signal.NotifyContext(ctx, syscall.SIGTERM)
	unwatch := context.AfterFunc(shutdown, func() {
		// libkrun exits this process on poweroff. Never wait for our own disk lock.
		timer := time.AfterFunc(shutdownGrace, func() {
			slog.ErrorContext(ctx, "owner shutdown timed out, forcing exit")
			forceExit()
		})
		context.AfterFunc(ctx, func() { timer.Stop() })

		var d net.Dialer

		conn, err := d.DialContext(ctx, "unix", path)
		if err != nil {
			slog.ErrorContext(ctx, "connect for owner shutdown", "error", err)
			return
		}
		defer func() { _ = conn.Close() }()

		var req proto.Request

		req.Op = proto.OpStop
		if _, err := exchange(conn, req); err != nil {
			slog.ErrorContext(ctx, "request owner shutdown", "error", err)
		}
	})

	return func() {
		unwatch()
		stop()
	}
}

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
	grace, cancel := context.WithTimeout(ctx, shutdownGrace)
	defer cancel()

	_, err := m.live(grace, proto.OpStop, []string{name}, nil, io.Discard, io.Discard)
	if !errors.Is(grace.Err(), context.DeadlineExceeded) {
		return err
	}

	_, err = m.live(ctx, proto.OpStop, []string{name, "--force"}, nil, io.Discard, io.Discard)

	return err
}
