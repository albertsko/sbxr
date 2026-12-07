package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/spf13/cobra"
)

func envCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	return &cobra.Command{
		Use: "env NAME", Short: "Print a shell command that points Docker at a VM", Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			store, err := commandStore()
			if err != nil {
				return err
			}

			if _, err := store.Read(args[0]); err != nil {
				return fmt.Errorf("read VM: %w", err)
			}

			socket := filepath.Join(store.Run, "vms", args[0], "docker.sock")
			if err := paths.CheckSocketPath(socket); err != nil {
				return fmt.Errorf("check Docker socket path: %w", err)
			}

			line := "export DOCKER_HOST=" + shellQuote("unix://"+socket)
			if _, err := fmt.Fprintln(command.OutOrStdout(), line); err != nil {
				return fmt.Errorf("write Docker environment: %w", err)
			}

			return nil
		},
	}
}

// shellQuote returns value as one POSIX shell word, single-quoted unless every byte is safe.
func shellQuote(value string) string {
	const safe = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-"
	if value != "" && strings.Trim(value, safe) == "" {
		return value
	}

	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
