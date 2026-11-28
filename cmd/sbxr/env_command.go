package main

import (
	"fmt"

	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
)

type envOutput struct {
	Host          string `json:"host"`
	DockerContext string `json:"docker_context"`
	Export        string `json:"export"`
}

func newEnvCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "env [name]",
		Short: "Print the Docker context environment for a host VM",
		Args:  maximumOneArg,
		RunE: func(command *cobra.Command, args []string) error {
			name, err := resolveHostName(command.Context(), deps, hostFlag, args)
			if err != nil {
				return err
			}

			contextName := "sbxr-" + string(name)
			result := envOutput{
				Host:          string(name),
				DockerContext: contextName,
				Export:        "export DOCKER_CONTEXT=" + contextName,
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				if err := display.Line(result.Export); err != nil {
					return fmt.Errorf("write environment: %w", err)
				}

				return nil
			})
		},
	}
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}
