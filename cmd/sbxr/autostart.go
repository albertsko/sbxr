package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func autostartCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	return &cobra.Command{
		Use: "autostart NAME on|off", Short: "Save whether a stopped VM starts at login", Args: cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			if args[1] != "on" && args[1] != "off" {
				return fmt.Errorf("autostart value %q: want on or off", args[1])
			}

			store, err := commandStore()
			if err != nil {
				return fmt.Errorf("set autostart: %w", err)
			}

			return store.SetAutostart(args[0], args[1] == "on")
		},
	}
}
