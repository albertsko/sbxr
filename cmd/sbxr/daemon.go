package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/albertsko/sbxr/internal/guestdist"
	"github.com/albertsko/sbxr/internal/host/layout"
	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/paths"
)

func init() {
	registerHiddenCommand("__daemon", runDaemon)
}

func runDaemon(args []string, stderr io.Writer) error {
	if len(args) != 0 {
		_, _ = fmt.Fprintln(stderr, "usage: sbxr __daemon")
		return errUsage
	}

	logger := slog.New(slog.NewJSONHandler(stderr, nil))

	dirs, err := paths.Resolve()
	if err != nil {
		return fmt.Errorf("resolve daemon directories: %w", err)
	}

	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find daemon executable: %w", err)
	}

	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return fmt.Errorf("resolve daemon executable: %w", err)
	}

	builtin, err := releaseGuest(guestVersion, guestDigest)
	if err != nil {
		return err
	}

	var (
		image layout.Paths
		guest func(context.Context) (guestdist.Payload, error)
	)

	if builtin.Digest == "" {
		image, err = layout.Find()
	} else {
		image, err = layout.FindHost()

		store := newGuestStore(dirs.Cache, dirs.State)
		if _, currentErr := store.Current(builtin); currentErr != nil {
			return fmt.Errorf("select daemon guest: %w", currentErr)
		}

		guest = func(ctx context.Context) (guestdist.Payload, error) {
			current, err := store.Current(builtin)
			if err != nil {
				return guestdist.Payload{}, fmt.Errorf("select launch guest: %w", err)
			}

			return store.Ensure(ctx, current)
		}
	}

	if err != nil {
		return fmt.Errorf("find daemon VM payloads: %w", err)
	}

	service, err := daemon.New(daemon.Options{
		Dirs:           dirs,
		Executable:     executable,
		Version:        buildVersion(),
		Image:          image,
		Guest:          guest,
		Logger:         logger,
		Hooks:          daemonHooks(),
		ReloadInterval: 0,
		RestartBackoff: 0,
		StopTimeout:    0,
	})
	if err != nil {
		return fmt.Errorf("create daemon: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := service.Serve(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}

		return fmt.Errorf("serve daemon: %w", err)
	}

	return nil
}
