package main

import (
	"errors"
	"fmt"
	"io"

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
				return fmt.Errorf("stop it first with sbxr vm stop %s: %w", args[0], err)
			}

			return err //nolint:wrapcheck // Store.Export owns the operation context.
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
		if errors.Is(err, vmstore.ErrBusy) {
			return fmt.Errorf("choose an unused name or retry after the other operation finishes: %w", err)
		}

		return reportImportedVM(args[1], result, err, command.ErrOrStderr())
	}

	return command
}

func reportImportedVM(name string, result vmstore.ImportResult, err error, writer io.Writer) error {
	if !result.Published {
		return err
	}

	for _, host := range result.DroppedHosts {
		if _, writeErr := fmt.Fprintf(writer,
			"Dropped credential rule for %s; re-add with sbxr vm cred add %s --host %s --secret SECRET\n",
			host, name, host); writeErr != nil {
			return errors.Join(
				err,
				fmt.Errorf("VM was imported but writing credential diagnostics failed: %w", writeErr),
			)
		}
	}

	return err
}
