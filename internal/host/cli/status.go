package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/albertsko/sbxr/internal/host/config"
	"github.com/albertsko/sbxr/internal/host/runtime"
)

func writeText(cmd *cobra.Command, text string) error {
	if _, err := fmt.Fprint(cmd.OutOrStdout(), text); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

func writeJSON(cmd *cobra.Command, value any) error {
	if err := json.NewEncoder(cmd.OutOrStdout()).Encode(value); err != nil {
		return fmt.Errorf("write JSON: %w", err)
	}

	return nil
}

func selected(args []string) (config.Store, string, error) {
	store, err := config.Open()
	if err != nil {
		return store, "", fmt.Errorf("locate settings: %w", err)
	}

	var name string
	if len(args) > 0 {
		name = args[0]
		if err := config.ValidateName(name); err != nil {
			return store, "", fmt.Errorf("invalid VM name: %w", err)
		}
	}

	name, err = store.Resolve(name)
	if err != nil {
		return store, "", fmt.Errorf("select VM: %w", err)
	}

	return store, name, nil
}

func newUse() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = "use NAME"
	cmd.Short = "Select the default VM"
	cmd.Example = "  sbxr use dev"
	cmd.Args = cobra.ExactArgs(1)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		store, err := config.Open()
		if err != nil {
			return fmt.Errorf("locate settings: %w", err)
		}

		if err := store.Use(args[0]); err != nil {
			return fmt.Errorf("select VM: %w", err)
		}

		return writeText(cmd, "Default VM: "+args[0]+"\n")
	}

	return cmd
}

type summary struct {
	Name    string `json:"name"`
	Default bool   `json:"default"`
	State   string `json:"state"`
	Source  string `json:"source"`
}

func newList() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = "ls"
	cmd.Short = "List installed VMs (* marks the default)"
	cmd.Example = "  sbxr ls --json"
	cmd.Args = cobra.NoArgs
	jsonOutput := cmd.Flags().Bool("json", false, "Print JSON")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		rows, err := list()
		if err != nil {
			return err
		}

		if *jsonOutput {
			return writeJSON(cmd, rows)
		}

		if len(rows) == 0 {
			return writeText(cmd, "No VMs installed. Run 'sbxr add NAME'.\n")
		}

		var text strings.Builder

		table := tabwriter.NewWriter(&text, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(table, "  NAME\tSTATE\tIMAGE")

		for _, row := range rows {
			mark := " "
			if row.Default {
				mark = "*"
			}

			_, _ = fmt.Fprintf(table, "%s %s\t%s\t%s\n", mark, row.Name, row.State, row.Source)
		}

		if err := table.Flush(); err != nil {
			return fmt.Errorf("format VM list: %w", err)
		}

		return writeText(cmd, text.String())
	}

	return cmd
}

func list() ([]summary, error) {
	store, err := config.Open()
	if err != nil {
		return nil, fmt.Errorf("locate settings: %w", err)
	}

	names, err := store.List()
	if err != nil {
		return nil, fmt.Errorf("list VMs: %w", err)
	}

	current, err := store.Current()
	if err != nil {
		return nil, fmt.Errorf("read selection: %w", err)
	}

	rows := make([]summary, 0, len(names))
	for _, name := range names {
		meta, _, err := store.Load(name)
		if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", name, err)
		}

		state, err := vmState(store, name)
		if err != nil {
			return nil, err
		}

		rows = append(rows, summary{
			Name:    name,
			Default: current == name || current == "" && len(names) == 1,
			State:   state,
			Source:  meta.Source,
		})
	}

	return rows, nil
}

const stopped = "stopped"

func vmState(store config.Store, name string) (string, error) {
	running, err := store.Running(name)
	if err != nil {
		return "", fmt.Errorf("check %s: %w", name, err)
	}

	if running {
		return "running", nil
	}

	return stopped, nil
}

type status struct {
	Name      string `json:"name"`
	Source    string `json:"source"`
	Digest    string `json:"digest"`
	Arch      string `json:"arch"`
	Disk      string `json:"disk"`
	CPU       int    `json:"cpu"`
	Mem       string `json:"mem"`
	Autostart bool   `json:"autostart"`
	State     string `json:"state"`
	Workload  string `json:"workload"`
	Docker    bool   `json:"docker_available"`
	SSH       bool   `json:"ssh_agent_available"`
}

func newStatus() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = "status [NAME]"
	cmd.Short = "Show VM resources and runtime state"
	cmd.Example = "  sbxr status dev"
	cmd.Args = cobra.MaximumNArgs(1)
	jsonOutput := cmd.Flags().Bool("json", false, "Print JSON")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		store, name, err := selected(args)
		if err != nil {
			return err
		}

		meta, settings, err := store.Load(name)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", name, err)
		}

		state, err := vmState(store, name)
		if err != nil {
			return err
		}

		workload, docker, ssh := stopped, false, false
		if state != stopped {
			workload, docker, ssh = runtime.Inspect(cmd.Context(), store.State, name)
		}

		result := status{
			Name: name, Source: meta.Source, Digest: meta.Digest, Arch: meta.Arch, Disk: meta.Disk,
			CPU: settings.CPU, Mem: settings.Mem, Autostart: settings.Autostart,
			State: state, Workload: workload, Docker: settings.Docker && docker, SSH: ssh,
		}
		if *jsonOutput {
			return writeJSON(cmd, result)
		}

		return writeText(cmd, fmt.Sprintf("Name: %s\nImage: %s\nDigest: %s\nArchitecture: %s\nCPU: %d\nMemory: %s\nDisk: %s\nState: %s\nWorkload: %s\nAutostart: %t\nDocker available: %t\nSSH agent available: %t\n",
			name, meta.Source, meta.Digest, meta.Arch, settings.CPU, settings.Mem, meta.Disk,
			result.State, result.Workload, settings.Autostart, result.Docker, result.SSH))
	}

	return cmd
}
