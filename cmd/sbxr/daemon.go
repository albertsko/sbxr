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

	"github.com/albertsko/sbxr/internal/host/layout"
	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/paths"
)

//nolint:unused // The Stage 2 merge lane dispatches the hidden command from main.go.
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

	image, err := layout.Find()
	if err != nil {
		return fmt.Errorf("find daemon VM payloads: %w", err)
	}

	service, err := daemon.New(daemon.Options{
		Dirs:           dirs,
		Executable:     executable,
		Version:        buildVersion(),
		Image:          image,
		Logger:         logger,
		Hooks:          daemon.Hooks{},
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
