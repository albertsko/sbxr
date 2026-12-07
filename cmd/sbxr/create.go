package main

import (
	"fmt"
	"os"
	"runtime"

	"github.com/albertsko/sbxr/internal/host/oci"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/vmrun"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/spf13/cobra"
)

func vmCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands specify only their supported behavior.
	command := &cobra.Command{Use: "vm", Short: "Manage persistent VMs"}
	command.AddCommand(createCommand(), execCommand(), shellCommand(), exportCommand(), importCommand())
	command.AddCommand(lifecycleCommands()...)

	return command
}

func createCommand() *cobra.Command {
	config := vm.DefaultConfig(vm.Image{}, runtime.GOARCH)

	var ref string
	//nolint:exhaustruct_v5 // Cobra commands specify only their supported behavior.
	command := &cobra.Command{Use: "create NAME", Short: "Install an OCI image into a new VM", Args: cobra.ExactArgs(1)}
	command.Flags().StringVar(&ref, "image", "ghcr.io/albertsko/sbxr-docker:latest", "OCI image reference")
	command.Flags().Int64Var(&config.CPUs, "cpus", config.CPUs, "Virtual CPUs")
	command.Flags().Int64Var(&config.MemoryMiB, "memory-mib", config.MemoryMiB, "Memory in MiB")
	command.Flags().Int64Var(&config.DiskGiB, "disk-gib", config.DiskGiB, "Disk size in GiB")
	command.Flags().BoolVar(&config.Autostart, "autostart", false, "Save autostart preference")
	command.RunE = func(command *cobra.Command, args []string) error {
		if err := paths.ValidateVMName(args[0]); err != nil {
			return fmt.Errorf("create VM: %w", err)
		}

		dirs, err := paths.Resolve()
		if err != nil {
			return fmt.Errorf("resolve VM directories: %w", err)
		}

		image, layers, err := oci.Pull(command.Context(), dirs.Cache, ref, runtime.GOARCH)
		if err != nil {
			return fmt.Errorf("pull VM image: %w", err)
		}

		config.Image = image

		store := vmstore.Store{State: dirs.State, Cache: dirs.Cache, Run: dirs.Runtime}
		if err := store.Create(args[0], config, func(stage string, lock *os.File) error {
			return vmrun.Install(command.Context(), store, stage, lock, config, layers)
		}); err != nil {
			return fmt.Errorf("create VM: %w", err)
		}

		return nil
	}

	return command
}

func vmChildCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Hidden commands receive configuration through inherited pipes.
	return &cobra.Command{
		Use:    "__vm NAME",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE:   func(_ *cobra.Command, _ []string) error { return vmrun.Child() },
	}
}
