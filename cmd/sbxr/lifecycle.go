package main

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/vmrun"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/spf13/cobra"
)

func lifecycleCommands() []*cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	start := &cobra.Command{Use: "start NAME", Short: "Start a VM", Args: cobra.ExactArgs(1)}
	portFlags(start)
	start.RunE = func(command *cobra.Command, args []string) error {
		ports, err := requestedPorts(command)
		if err != nil {
			return err
		}

		store, err := commandStore()
		if err != nil {
			return fmt.Errorf("VM lifecycle: %w", err)
		}

		_, err = vmrun.Start(command.Context(), store, args[0], ports)
		if err != nil {
			return fmt.Errorf("start VM: %w", err)
		}

		return nil
	}

	var force bool

	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	stop := &cobra.Command{Use: "stop NAME", Short: "Stop a VM", Args: cobra.ExactArgs(1)}
	stop.Flags().BoolVar(&force, "force", false, "Kill the VM child")
	stop.RunE = func(command *cobra.Command, args []string) error {
		store, err := commandStore()
		if err != nil {
			return fmt.Errorf("VM lifecycle: %w", err)
		}

		return vmrun.Stop(command.Context(), store, args[0], force)
	}
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	remove := &cobra.Command{Use: "rm NAME", Short: "Remove a stopped VM", Args: cobra.ExactArgs(1)}
	remove.RunE = func(_ *cobra.Command, args []string) error {
		store, err := commandStore()
		if err != nil {
			return fmt.Errorf("VM lifecycle: %w", err)
		}

		return store.Remove(args[0])
	}

	return []*cobra.Command{start, stop, remove, listCommand(), credentialCommand()}
}

func commandStore() (vmstore.Store, error) {
	dirs, err := paths.Resolve()
	if err != nil {
		return vmstore.Store{}, fmt.Errorf("resolve VM directories: %w", err)
	}

	return vmstore.Store{State: dirs.State, Cache: dirs.Cache, Run: dirs.Runtime}, nil
}

func hostCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{
		Use:    "__vm-host NAME",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			ports, err := requestedPorts(command)
			if err != nil {
				return err
			}

			vmrun.Version = buildVersion()
			store := vmstore.Store{
				State: os.Getenv("SBXR_PRIVATE_STATE"),
				Run:   os.Getenv("SBXR_PRIVATE_RUN"),
				Cache: os.Getenv("SBXR_PRIVATE_CACHE"),
			}

			return vmrun.Host(command.Context(), store, args[0], ports)
		},
	}
	portFlags(command)

	return command
}

func portFlags(command *cobra.Command) {
	command.Flags().StringArrayP("publish", "p", nil, "Publish [address:]host-port:guest-port[/tcp|udp]")
	command.Flags().Bool("clear-ports", false, "Clear saved published ports")
}

//nolint:nilnil // A nil override explicitly means reuse the saved ports.
func requestedPorts(command *cobra.Command) (*[]vm.Port, error) {
	clearPorts, _ := command.Flags().GetBool("clear-ports")

	specs, _ := command.Flags().GetStringArray("publish")
	if clearPorts && command.Flags().Changed("publish") {
		return nil, fmt.Errorf("cannot combine --clear-ports with -p")
	}

	if !clearPorts && !command.Flags().Changed("publish") {
		return nil, nil
	}

	ports := make([]vm.Port, 0, len(specs))
	for _, spec := range specs {
		port, err := vm.ParsePort(spec)
		if err != nil {
			return nil, fmt.Errorf("parse -p %q: %w", spec, err)
		}

		ports = append(ports, port)
	}

	return &ports, nil
}

type listEntry struct {
	Name string `json:"name"`
	proto.Status
	Autostart bool     `json:"autostart"`
	Image     string   `json:"image"`
	Ports     []string `json:"ports"`
}

func listCommand() *cobra.Command {
	var asJSON bool

	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{Use: "ls", Short: "List VM definitions and live status", Args: cobra.NoArgs}
	command.Flags().BoolVar(&asJSON, "json", false, "Print a JSON array")
	command.RunE = func(command *cobra.Command, _ []string) error {
		store, err := commandStore()
		if err != nil {
			return fmt.Errorf("VM lifecycle: %w", err)
		}

		names, err := store.Names()
		if err != nil {
			return fmt.Errorf("VM lifecycle: %w", err)
		}

		entries := make([]listEntry, 0, len(names))
		for _, name := range names {
			config, err := store.Read(name)
			if err != nil {
				return fmt.Errorf("VM lifecycle: %w", err)
			}

			status, err := vmrun.Status(command.Context(), store, name)
			if err != nil {
				return fmt.Errorf("VM lifecycle: %w", err)
			}

			ports := make([]string, 0, len(config.Ports))
			for _, port := range config.Ports {
				ports = append(ports, port.String())
			}

			entries = append(
				entries,
				listEntry{
					Name:      name,
					Status:    status,
					Autostart: config.Autostart,
					Image:     config.Image.Ref,
					Ports:     ports,
				},
			)
		}

		if asJSON {
			if err := json.MarshalWrite(command.OutOrStdout(), entries); err != nil {
				return fmt.Errorf("write VM list: %w", err)
			}

			_, err := fmt.Fprintln(command.OutOrStdout())
			if err != nil {
				return fmt.Errorf("write VM list: %w", err)
			}

			return nil
		}

		writer := tabwriter.NewWriter(command.OutOrStdout(), 0, 4, 2, ' ', 0)

		_, _ = fmt.Fprintln(writer, "NAME\tSTATE\tWORKLOAD\tAUTOSTART\tIMAGE\tPORTS")
		for _, entry := range entries {
			_, _ = fmt.Fprintf(
				writer,
				"%s\t%s\t%s\t%t\t%s\t%s\n",
				entry.Name,
				entry.State,
				entry.Workload,
				entry.Autostart,
				entry.Image,
				strings.Join(entry.Ports, ","),
			)
		}

		return writer.Flush()
	}

	return command
}
