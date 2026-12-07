package main

import (
	"errors"
	"fmt"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/spf13/cobra"
)

func exportCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands specify only their supported behavior.
	command := &cobra.Command{Use: "export NAME FILE", Short: "Archive a stopped VM", Args: cobra.ExactArgs(2)}
	command.RunE = func(command *cobra.Command, args []string) error {
		store, err := commandStore()
		if err != nil {
			return fmt.Errorf("export VM: %w", err)
		}

		if err := store.Export(command.Context(), args[0], args[1]); err != nil {
			if errors.Is(err, vmstore.ErrBusy) {
				return fmt.Errorf("export VM: stop it first with sbxr vm stop %s: %w", args[0], err)
			}

			return fmt.Errorf("export VM: %w", err)
		}

		return nil
	}

	return command
}

func importCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands specify only their supported behavior.
	command := &cobra.Command{
		Use:   "import FILE NAME",
		Short: "Restore a stopped VM from an archive",
		Args:  cobra.ExactArgs(2),
	}
	command.RunE = func(command *cobra.Command, args []string) error {
		store, err := commandStore()
		if err != nil {
			return fmt.Errorf("import VM: %w", err)
		}

		result, err := store.Import(command.Context(), args[0], args[1])
		if result.Published {
			for _, host := range result.DroppedHosts {
				if _, writeErr := fmt.Fprintf(command.ErrOrStderr(),
					"Dropped credential rule for %s; re-add with sbxr vm cred add %s --host %s --secret SECRET\n",
					host, args[1], host); writeErr != nil {
					err = errors.Join(
						err,
						fmt.Errorf("VM was imported but writing credential diagnostics failed: %w", writeErr),
					)

					break
				}
			}
		}

		if errors.Is(err, vmstore.ErrBusy) {
			return fmt.Errorf("import VM: stop it first with sbxr vm stop %s: %w", args[1], err)
		}

		if err != nil {
			return fmt.Errorf("import VM: %w", err)
		}

		return nil
	}

	return command
}
