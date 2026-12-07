package main

import (
	"errors"
	"fmt"
	"log/slog"
	"syscall"

	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/spf13/cobra"
)

func daemonCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // The hidden process uses only these Cobra options.
	return &cobra.Command{
		Use:    "__daemon",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			syscall.Umask(0o077) // Only the dedicated daemon process changes its creation mask.

			store, err := commandStore()
			if err != nil {
				return err
			}

			logger := slog.New(slog.NewTextHandler(command.ErrOrStderr(), nil))

			err = daemon.Run(command.Context(), store, buildVersion(), logger)
			if errors.Is(err, daemon.ErrDetached) {
				return commandExitError(1)
			}

			if err != nil {
				return fmt.Errorf("run daemon: %w", err)
			}

			return nil
		},
	}
}
