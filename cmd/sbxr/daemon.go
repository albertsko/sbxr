package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/unit"
	"github.com/spf13/cobra"
)

type daemonStatus struct {
	Unit          unit.Status `json:"unit"`
	DaemonRunning bool        `json:"daemon_running"`
	DaemonVersion string      `json:"daemon_version"`
	CLIVersion    string      `json:"cli_version"`
	Error         string      `json:"error"`
}

func daemonControlCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{Use: "daemon", Short: "Manage the per-user daemon", Args: cobra.NoArgs}
	for _, action := range []string{"install", "uninstall"} {
		//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
		child := &cobra.Command{Use: action, Short: action + " the per-user daemon unit", Args: cobra.NoArgs}
		child.RunE = func(command *cobra.Command, _ []string) error {
			manager, _, err := daemonUnit()
			if err != nil {
				return err
			}

			if action == "install" {
				err = manager.Install(command.Context())
			} else {
				err = manager.Uninstall(command.Context())
			}

			if errors.Is(err, unit.ErrReloadRequired) {
				_, err = fmt.Fprintln(
					command.ErrOrStderr(),
					"Daemon configuration changed. Run sbxr daemon uninstall && sbxr daemon install to apply it.",
				)
			}

			if err != nil {
				return fmt.Errorf("daemon %s: %w", action, err)
			}

			_, err = fmt.Fprintln(command.OutOrStdout(), action+": "+manager.Path())
			if err != nil {
				return fmt.Errorf("write daemon result: %w", err)
			}

			return nil
		}
		command.AddCommand(child)
	}

	var asJSON bool
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	status := &cobra.Command{Use: "status", Short: "Show native unit and daemon state", Args: cobra.NoArgs}
	status.Flags().BoolVar(&asJSON, "json", false, "Print a JSON object")
	status.RunE = func(command *cobra.Command, _ []string) error {
		record, statusErr := observeDaemon(command.Context())
		if asJSON {
			if err := json.MarshalWrite(command.OutOrStdout(), record); err != nil {
				return fmt.Errorf("write daemon status: %w", err)
			}

			if _, err := fmt.Fprintln(command.OutOrStdout()); err != nil {
				return fmt.Errorf("write daemon status: %w", err)
			}

			return statusErr
		}

		_, err := fmt.Fprintf(
			command.OutOrStdout(),
			"Installed: %t\nLoaded: %t\nRunning: %t\nPID: %d\n"+
				"Daemon running: %t\nDaemon version: %s\nCLI version: %s\n",
			record.Unit.Installed,
			record.Unit.Loaded,
			record.Unit.Running,
			record.Unit.PID,
			record.DaemonRunning,
			record.DaemonVersion,
			record.CLIVersion,
		)

		return errors.Join(statusErr, err)
	}
	command.AddCommand(status)

	return command
}

func daemonUnit() (*unit.Manager, paths.Dirs, error) {
	dirs, err := paths.Resolve()
	if err != nil {
		return nil, paths.Dirs{}, fmt.Errorf("resolve daemon directories: %w", err)
	}

	executable, err := unit.ExecutablePath(os.Args[0])
	if err != nil {
		return nil, dirs, fmt.Errorf("resolve daemon executable: %w", err)
	}

	environment := make(map[string]string)

	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"} {
		if value, ok := os.LookupEnv(name); ok {
			environment[name] = value
		}
	}

	//nolint:exhaustruct_v5 // The native production label and default logger are intentional.
	manager, err := unit.New(unit.Options{
		Executable: executable, Home: os.Getenv("HOME"),
		ConfigHome: filepath.Dir(dirs.Config), StateHome: filepath.Dir(dirs.State), Environment: environment,
	})
	if err != nil {
		return nil, dirs, fmt.Errorf("configure daemon unit: %w", err)
	}

	return manager, dirs, nil
}

func observeDaemon(ctx context.Context) (daemonStatus, error) {
	//nolint:exhaustruct_v5 // Missing daemon and unit fields start at their observed zero values.
	result := daemonStatus{CLIVersion: buildVersion()}

	manager, dirs, err := daemonUnit()
	if err == nil {
		nativeCtx, cancelNative := context.WithTimeout(ctx, 5*time.Second)
		result.Unit, err = manager.Status(nativeCtx)

		cancelNative()

		nativeErr := err

		daemonCtx, cancelDaemon := context.WithTimeout(ctx, 5*time.Second)
		result.DaemonVersion, err = (daemon.Client{Run: dirs.Runtime}).Observe(daemonCtx)

		cancelDaemon()

		result.DaemonRunning = err == nil
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}

		err = errors.Join(nativeErr, err)
	}

	if err != nil {
		result.Error = err.Error()
	}

	return result, err
}
