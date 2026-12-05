package main

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const hostTableHeaders = "NAME,STATE,CONFIG,PUBLISHED PORTS,RESIDENT"

func newHostCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "host",
		Short: "Manage Docker host VMs",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(
		newHostCreateCommand(deps, flags),
		newHostListCommand(deps, flags),
		newHostStatusCommand(deps, flags),
		newHostStartCommand(deps, flags),
		newHostStopCommand(deps, flags),
		newHostRemoveCommand(deps, flags),
		newHostUseCommand(deps, flags),
		newHostShellCommand(deps, flags),
	)

	return command
}

func newHostCreateCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "create <name>",
		Short: "Create a host VM and Docker context",
		Args:  exactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			name, err := config.ParseHostName(args[0])
			if err != nil {
				return usageError(err.Error())
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.HostCreateResult
			if err := client.Call(
				command.Context(),
				api.MethodHostCreate,
				api.HostCreateRequest{Name: string(name)},
				&result,
			); err != nil {
				return fmt.Errorf("create host %s: %w", name, err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Table(
					append(hostHeaders(), "DOCKER CONTEXT"),
					[][]string{append(hostRows([]api.Host{result.Host})[0], result.DockerContext)},
				)
			})
		},
	}
}

func newHostListCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   listCommandUse,
		Short: "List host VMs",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.HostListResult
			if err := client.Call(
				command.Context(),
				api.MethodHostList,
				api.HostListRequest{},
				&result,
			); err != nil {
				return fmt.Errorf("list hosts: %w", err)
			}

			slices.SortFunc(result.Hosts, func(left, right api.Host) int {
				return strings.Compare(left.Name, right.Name)
			})

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Table(hostHeaders(), hostRows(result.Hosts))
			})
		},
	}
}

func newHostStatusCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "status [name]",
		Short: "Show one host VM's state and resource use",
		Args:  maximumOneArg,
		RunE: func(command *cobra.Command, args []string) error {
			name, err := resolveHostName(command.Context(), deps, hostFlag, args)
			if err != nil {
				return err
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.HostStatusResult
			if err := client.Call(
				command.Context(),
				api.MethodHostStatus,
				api.HostStatusRequest{Name: string(name)},
				&result,
			); err != nil {
				return fmt.Errorf("get host %s status: %w", name, err)
			}

			return renderHostResult(deps, flags, result, result.Host)
		},
	}
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}

func newHostStartCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "start [name]",
		Short: "Start one host VM",
		Args:  maximumOneArg,
		RunE: func(command *cobra.Command, args []string) error {
			name, err := resolveHostName(command.Context(), deps, hostFlag, args)
			if err != nil {
				return err
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.HostStartResult
			if err := client.Call(
				command.Context(),
				api.MethodHostStart,
				api.HostStartRequest{Name: string(name)},
				&result,
			); err != nil {
				return fmt.Errorf("start host %s: %w", name, err)
			}

			return renderHostResult(deps, flags, result, result.Host)
		},
	}
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}

func newHostStopCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "stop [name]",
		Short: "Stop one host VM",
		Args:  maximumOneArg,
		RunE: func(command *cobra.Command, args []string) error {
			name, err := resolveHostName(command.Context(), deps, hostFlag, args)
			if err != nil {
				return err
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.HostStopResult
			if err := client.Call(
				command.Context(),
				api.MethodHostStop,
				api.HostStopRequest{Name: string(name)},
				&result,
			); err != nil {
				return fmt.Errorf("stop host %s: %w", name, err)
			}

			return renderHostResult(deps, flags, result, result.Host)
		},
	}
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}

func newHostRemoveCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "remove [name]",
		Short: "Remove one host VM and all of its state",
		Args:  maximumOneArg,
		RunE: func(command *cobra.Command, args []string) error {
			name, err := resolveHostName(command.Context(), deps, hostFlag, args)
			if err != nil {
				return err
			}

			confirmed, err := confirm(
				deps,
				flags,
				fmt.Sprintf("Remove host %s and all of its state?", name),
				"--yes",
			)
			if err != nil || !confirmed {
				return err
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.HostRemoveResult
			if err := client.Call(
				command.Context(),
				api.MethodHostRemove,
				api.HostRemoveRequest{Name: string(name)},
				&result,
			); err != nil {
				return fmt.Errorf("remove host %s: %w", name, err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Line("Removed host " + result.Name)
			})
		},
	}
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}

func newHostUseCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "use <name>",
		Short: "Set default_host without changing the current Docker context",
		Args:  exactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			name, err := config.ParseHostName(args[0])
			if err != nil {
				return usageError(err.Error())
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.HostUseResult
			if err := client.Call(
				command.Context(),
				api.MethodHostUse,
				api.HostUseRequest{Name: string(name)},
				&result,
			); err != nil {
				return fmt.Errorf("set default host %s: %w", name, err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Line("Default host: " + result.Name)
			})
		},
	}
}

func newHostShellCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "shell [name]",
		Short: "Open a debug shell in one host VM",
		Args:  maximumOneArg,
		RunE: func(command *cobra.Command, args []string) error {
			if flags.json {
				return usageError("host shell does not support --json because it carries a raw stream")
			}

			name, err := resolveHostName(command.Context(), deps, hostFlag, args)
			if err != nil {
				return err
			}

			rows, columns := terminalSize(deps.input)

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.HostShellResult

			connection, buffered, err := client.Switch(
				command.Context(),
				api.MethodHostShell,
				api.HostShellRequest{Name: string(name), Rows: rows, Columns: columns},
				&result,
			)
			if err != nil {
				return fmt.Errorf("open shell for host %s: %w", name, err)
			}

			stopResize := watchShellSize(
				command.Context(),
				deps.input,
				connection.RemoteAddr(),
				api.HostShellResizeRequest{
					Capability: result.Capability, Rows: rows, Columns: columns,
				},
			)
			defer stopResize()

			if err := localcli.Relay(deps.input, deps.output, connection, buffered); err != nil {
				return fmt.Errorf("relay shell for host %s: %w", name, err)
			}

			return nil
		},
	}
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}

func renderHostResult(
	deps *commandDeps,
	flags *globalFlags,
	value any,
	host api.Host,
) error {
	return renderData(deps, flags, value, func(display localcli.Renderer) error {
		if err := display.Table(hostHeaders(), hostRows([]api.Host{host})); err != nil {
			return fmt.Errorf("write host status: %w", err)
		}

		if err := renderIdleStatus(display, host.Idle); err != nil {
			return err
		}

		if host.CA.Phase == "" {
			return nil
		}

		return display.Table(
			[]string{
				"CA PHASE",
				"ACTIVE STORE",
				"DESIRED STORE",
				generationHeader,
				"PUBLISHED",
				"FINGERPRINT",
				"REASON",
				"FIX",
			},
			[][]string{{
				host.CA.Phase,
				host.CA.ActiveStore,
				host.CA.DesiredStore,
				strconv.FormatUint(host.CA.Generation, 10),
				strconv.FormatUint(host.CA.PublishedGeneration, 10),
				host.CA.Fingerprint,
				host.CA.Reason,
				host.CA.Fix,
			}},
		)
	})
}

func renderIdleStatus(display localcli.Renderer, status api.IdleStatus) error {
	kinds := make([]string, 0, len(status.Activity))
	for _, item := range status.Activity {
		kinds = append(kinds, fmt.Sprintf("%s:%d", item.Kind, item.Count))
	}

	formatMS := func(ms *int64) string {
		if ms == nil {
			return "-"
		}

		return (time.Duration(*ms) * time.Millisecond).String()
	}
	formatTime := func(at *time.Time) string {
		if at == nil {
			return "-"
		}

		return at.UTC().Format(time.RFC3339Nano)
	}

	outcome := "-"
	if status.LastAttempt != nil {
		outcome = *status.LastAttempt
	}

	err := display.Table(
		[]string{"IDLE", "REASON", "ACTIVITY", "REMAINING", "DEADLINE", "LAST WAKE", "DURATION", "ATTEMPT"},
		[][]string{{
			status.Phase, status.Reason, strings.Join(kinds, ","), formatMS(status.RemainingMS),
			formatTime(status.Deadline), formatTime(status.LastWakeAt), formatMS(status.LastWakeDurationMS), outcome,
		}},
	)
	if err != nil {
		return fmt.Errorf("display idle status: %w", err)
	}

	return nil
}

func hostHeaders() []string {
	return strings.Split(hostTableHeaders, ",")
}

func terminalSize(input io.Reader) (uint16, uint16) {
	file, ok := input.(interface{ Fd() uintptr })
	if !ok || !term.IsTerminal(file.Fd()) {
		return 0, 0
	}

	width, height, err := term.GetSize(file.Fd())
	if err != nil || width < 0 || height < 0 {
		return 0, 0
	}

	return uint16(min(height, int(^uint16(0)))), uint16(min(width, int(^uint16(0))))
}
