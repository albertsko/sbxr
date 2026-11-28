package main

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func newDaemonCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "daemon",
		Short: "Inspect or stop the per-user daemon",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(
		newDaemonStatusCommand(deps, flags),
		newDaemonStopCommand(deps, flags),
		newDaemonUninstallCommand(deps, flags),
	)

	return command
}

func newDaemonStatusCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "status",
		Short: "Show daemon and host VM status",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.DaemonStatusResult
			if err := client.Call(
				command.Context(),
				api.MethodDaemonStatus,
				api.DaemonStatusRequest{},
				&result,
			); err != nil {
				return fmt.Errorf("get daemon status: %w", err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				if err := display.Table(
					[]string{"VERSION", "PID", "UPTIME"},
					[][]string{{
						result.Version,
						strconv.Itoa(result.PID),
						strconv.FormatUint(result.UptimeSeconds, 10) + "s",
					}},
				); err != nil {
					return fmt.Errorf("render daemon details: %w", err)
				}

				if len(result.Hosts) == 0 {
					return nil
				}

				return display.Table(hostHeaders(), hostRows(result.Hosts))
			})
		},
	}
}

func newDaemonStopCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "stop",
		Short: "Stop all host VMs and the daemon",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			confirmed, err := confirm(deps, flags, "Stop the daemon and every host VM?", "--yes")
			if err != nil || !confirmed {
				return err
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.DaemonStopResult
			if err := client.Call(
				command.Context(),
				api.MethodDaemonStop,
				api.DaemonStopRequest{},
				&result,
			); err != nil {
				return fmt.Errorf("stop daemon: %w", err)
			}

			if err := deps.installer.Stop(command.Context()); err != nil {
				return fmt.Errorf("stop daemon user unit: %w", err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Line("Daemon stop accepted")
			})
		},
	}
}

func newDaemonUninstallCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "uninstall",
		Short: "Stop the daemon and remove its user unit",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			confirmed, err := confirm(deps, flags, "Stop every host VM and uninstall the daemon user unit?", "--yes")
			if err != nil || !confirmed {
				return err
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.DaemonStopResult
			if err := client.Call(
				command.Context(),
				api.MethodDaemonStop,
				api.DaemonStopRequest{},
				&result,
			); err != nil {
				return fmt.Errorf("stop daemon before uninstall: %w", err)
			}

			if err := deps.installer.Uninstall(command.Context()); err != nil {
				return fmt.Errorf("uninstall daemon user unit: %w", err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Line("Daemon user unit uninstalled")
			})
		},
	}
}
