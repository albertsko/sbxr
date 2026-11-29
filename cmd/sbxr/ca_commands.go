package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/proto/api"
)

type caExportOutput struct {
	Host       string `json:"host"`
	Path       string `json:"path"`
	Generation uint64 `json:"generation"`
}

func newCACommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "ca",
		Short: "Manage host VM certificate authorities",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(
		newCARotateCommand(deps, flags),
		newCAExportCommand(deps, flags),
	)

	return command
}

func newCARotateCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "rotate [host]",
		Short: "Rotate one host VM CA and publish it when the VM is running",
		Args:  maximumOneArg,
		RunE: func(command *cobra.Command, args []string) error {
			host, err := resolveHostName(command.Context(), deps, hostFlag, args)
			if err != nil {
				return err
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.CARotateResult
			if err := client.Call(
				command.Context(),
				api.MethodCARotate,
				api.CARotateRequest{Host: string(host)},
				&result,
			); err != nil {
				return fmt.Errorf("rotate CA for host %s: %w", host, err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				restarts := "-"
				if len(result.RestartContainers) != 0 {
					restarts = strings.Join(result.RestartContainers, ",")
				}

				return display.Table(
					[]string{generationHeader, "FINGERPRINT", "PENDING", "RESTART CONTAINERS"},
					[][]string{{
						strconv.FormatUint(result.Generation, 10),
						result.Fingerprint,
						strconv.FormatBool(result.Pending),
						restarts,
					}},
				)
			})
		},
	}
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}

func newCAExportCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	var output string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "export [host]",
		Short: "Write one host VM's public build trust bundle",
		Args:  maximumOneArg,
		RunE: func(command *cobra.Command, args []string) error {
			host, err := resolveHostName(command.Context(), deps, hostFlag, args)
			if err != nil {
				return err
			}

			if output == "" {
				return usageError("--output is required")
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.CAExportResult
			if err := client.Call(
				command.Context(),
				api.MethodCAExport,
				api.CAExportRequest{Host: string(host)},
				&result,
			); err != nil {
				return fmt.Errorf("export CA for host %s: %w", host, err)
			}

			path, err := writePublicBundle(output, result.BundlePEM)
			if err != nil {
				return err
			}

			rendered := caExportOutput{
				Host:       string(host),
				Path:       path,
				Generation: result.Generation,
			}

			return renderData(deps, flags, rendered, func(display localcli.Renderer) error {
				return display.Line("Wrote public CA bundle to " + path)
			})
		},
	}
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")
	command.Flags().StringVarP(&output, "output", "o", "", "public bundle output path")

	return command
}

func writePublicBundle(path string, bundle []byte) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve CA export path %q: %w", path, err)
	}

	directory := filepath.Dir(absolute)

	file, err := os.CreateTemp(directory, ".sbxr-ca-*.pem")
	if err != nil {
		return "", fmt.Errorf("create temporary CA export beside %q: %w", absolute, err)
	}

	temp := file.Name()
	defer func() {
		_ = file.Close()
		_ = os.Remove(temp)
	}()

	if err := file.Chmod(0o644); err != nil {
		return "", fmt.Errorf("set CA export mode: %w", err)
	}

	if _, err := file.Write(bundle); err != nil {
		return "", fmt.Errorf("write CA export: %w", err)
	}

	if err := file.Sync(); err != nil {
		return "", fmt.Errorf("sync CA export: %w", err)
	}

	if err := file.Close(); err != nil {
		return "", fmt.Errorf("close CA export: %w", err)
	}

	if err := os.Rename(temp, absolute); err != nil {
		return "", fmt.Errorf("replace CA export %q: %w", absolute, err)
	}

	directoryFile, err := os.Open(directory)
	if err != nil {
		return "", fmt.Errorf("open CA export directory: %w", err)
	}
	defer func() { _ = directoryFile.Close() }()

	if err := directoryFile.Sync(); err != nil && !errors.Is(err, os.ErrInvalid) {
		return "", fmt.Errorf("sync CA export directory: %w", err)
	}

	return absolute, nil
}
