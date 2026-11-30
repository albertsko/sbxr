package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/proto/api"
)

type initOutput struct {
	ConfigDir string              `json:"config_dir"`
	Unit      localcli.UnitStatus `json:"unit"`
}

func newInitCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "init",
		Short: "Check this machine and install the daemon user unit",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			return runInit(command.Context(), deps, flags)
		},
	}
}

func runInit(ctx context.Context, deps *commandDeps, flags *globalFlags) error {
	dirs, err := deps.directories()
	if err != nil {
		return err
	}

	executable, err := executablePath()
	if err != nil {
		return commandError(api.ErrorCodeAssertionFailure, "inspect running binary", err)
	}

	report := localcli.Doctor(ctx, localcli.DoctorOptions{
		Dirs:       dirs,
		Executable: executable,
		Environ:    deps.environ,
		GOOS:       "",
	})
	if err := doctorFailure(report); err != nil {
		return err
	}

	if err := initializeConfig(ctx, dirs.Config); err != nil {
		return err
	}

	if err := deps.installer.Install(ctx); err != nil {
		return commandError(api.ErrorCodeDaemonUnreachable, "install daemon user unit", err)
	}

	status, err := deps.installer.Status(ctx)
	if err != nil {
		return commandError(api.ErrorCodeDaemonUnreachable, "inspect daemon user unit", err)
	}

	result := initOutput{ConfigDir: dirs.Config, Unit: status}

	return renderData(deps, flags, result, func(display localcli.Renderer) error {
		return display.Table(
			[]string{"CONFIG", "UNIT", "RUNNING"},
			[][]string{{
				result.ConfigDir,
				fmt.Sprint(result.Unit.Installed),
				fmt.Sprint(result.Unit.Running),
			}},
		)
	})
}

func doctorFailure(report localcli.DoctorReport) error {
	failures := make([]string, 0)

	for _, check := range report.Checks {
		if check.Status == localcli.CheckFail {
			failures = append(failures, check.Name+": "+check.Detail)
		}
	}

	if len(failures) == 0 {
		return nil
	}

	return commandError(
		api.ErrorCodePolicyDenied,
		"physical host checks failed: "+strings.Join(failures, "; "),
		nil,
	)
}

func initializeConfig(ctx context.Context, configDir string) error {
	for _, dir := range []string{
		configDir,
		filepath.Join(configDir, "hosts"),
		filepath.Join(configDir, "presets"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return configError("create config directory "+dir, err)
		}
	}

	path := filepath.Join(configDir, "config.yaml")

	_, err := os.Stat(path)
	if err == nil {
		if _, err := config.NewGlobal(configDir).Load(ctx); err != nil {
			return configError("validate existing global config", err)
		}

		return nil
	}

	if !errors.Is(err, os.ErrNotExist) {
		return configError("inspect global config", err)
	}

	document, err := config.NewGlobalDocument(path, config.GlobalConfig{
		Version:     config.CurrentVersion,
		DefaultHost: nil,
		Defaults:    nil,
		DNS:         nil,
	})
	if err != nil {
		return configError("create initial global config", err)
	}

	if _, err := config.NewGlobal(configDir).Write(ctx, document, false); err != nil {
		return configError("write initial global config", err)
	}

	return nil
}
