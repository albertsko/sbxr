package main

import (
	"fmt"

	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func newDoctorCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "doctor",
		Short: "Check physical-host requirements",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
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
}
