package main

import (
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func newDoctorCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var containerID string

	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "doctor",
		Short: "Check physical-host requirements or container trust",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			if containerID != "" {
				return doctorContainer(command, deps, flags, hostFlag, containerID)
			}

			if hostFlag != "" {
				return usageError("--host requires --container")
			}

			dirs, err := deps.directories()
			if err != nil {
				return err
			}

			executable, err := executablePath()
			if err != nil {
				return commandError(api.ErrorCodeAssertionFailure, "inspect running binary", err)
			}

			report := localcli.Doctor(command.Context(), localcli.DoctorOptions{
				Dirs:       dirs,
				Executable: executable,
				Environ:    deps.environ,
				GOOS:       "",
			})

			builtin, err := releaseGuest(guestVersion, guestDigest)
			if err != nil {
				return err
			}

			report.Checks = append(report.Checks, doctorGuest(
				command.Context(), newGuestStore(dirs.Cache, dirs.State), builtin,
			))

			return renderData(deps, flags, report, func(display localcli.Renderer) error {
				rows := make([][]string, 0, len(report.Checks))
				for _, check := range report.Checks {
					rows = append(rows, []string{
						check.Name,
						string(check.Status),
						check.Detail,
					})
				}

				if len(rows) == 0 {
					return fmt.Errorf("doctor returned no checks")
				}

				return display.Table([]string{"CHECK", statusHeader, "DETAIL"}, rows)
			})
		},
	}
	command.Flags().StringVar(&containerID, "container", "", "show public trust injected into one container")
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}

func doctorContainer(
	command *cobra.Command,
	deps *commandDeps,
	flags *globalFlags,
	hostFlag, containerID string,
) error {
	host, err := resolveHostName(command.Context(), deps, hostFlag, nil)
	if err != nil {
		return err
	}

	client, err := deps.daemonClient()
	if err != nil {
		return err
	}

	var result api.DoctorContainerResult
	if err := client.Call(
		command.Context(),
		api.MethodDoctorContainer,
		api.DoctorContainerRequest{
			Host:        string(host),
			ContainerID: containerID,
		},
		&result,
	); err != nil {
		return fmt.Errorf("inspect container %s trust for host %s: %w", containerID, host, err)
	}

	return renderData(deps, flags, result, func(display localcli.Renderer) error {
		rows := make([][]string, 0, len(result.Injected)+len(result.Skipped))
		for _, variable := range result.Injected {
			rows = append(rows, []string{
				fmt.Sprint(result.Generation),
				variable,
				"injected",
				"",
			})
		}

		variables := make([]string, 0, len(result.Skipped))
		for variable := range result.Skipped {
			variables = append(variables, variable)
		}

		slices.Sort(variables)

		for _, variable := range variables {
			reason := result.Skipped[variable]
			rows = append(rows, []string{
				fmt.Sprint(result.Generation),
				variable,
				"preserved",
				reason,
			})
		}

		if len(rows) == 0 {
			rows = append(rows, []string{fmt.Sprint(result.Generation), "-", "none", ""})
		}

		return display.Table([]string{generationHeader, "VARIABLE", statusHeader, "DETAIL"}, rows)
	})
}
