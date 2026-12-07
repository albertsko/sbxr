// Command sbxr manages isolated VMs.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/albertsko/sbxr/internal/logging"
	"github.com/spf13/cobra"
)

var version = "dev" // Set through -ldflags.

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	crash := setupCrashFile(logger)
	err := run(os.Args[1:], os.Stdout, os.Stderr)

	if crash != nil {
		if cleanupErr := removeEmptyCrashFile(crash); cleanupErr != nil {
			logger.Warn("crash file cleanup failed", logging.Err(cleanupErr))
		}
	}

	if err != nil {
		if status, ok := errors.AsType[commandExitError](err); ok {
			os.Exit(int(status))
		}

		fmt.Fprintln(os.Stderr, "sbxr:", err)
		os.Exit(1)
	}
}

// setupCrashFile returns nil when the crash file is unavailable, because the
// CLI still works without it. Crashes then write only to stderr.
func setupCrashFile(logger *slog.Logger) *os.File {
	dir, err := crashDir()
	if err != nil {
		logger.Warn("crash file unavailable", logging.Err(err))

		return nil
	}

	file, err := openCrashFile(dir)
	if err != nil {
		logger.Warn("crash file unavailable", logging.Err(err))

		return nil
	}

	return file
}

func run(args []string, stdout, stderr io.Writer) error {
	//nolint:exhaustruct_v5 // Cobra commands set only the behavior used here.
	root := &cobra.Command{
		Use:           "sbxr",
		Short:         "Run isolated VMs",
		Version:       buildVersion(),
		SilenceErrors: true,
		SilenceUsage:  true,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 {
				return fmt.Errorf("unknown command %q for sbxr", args[0])
			}

			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error { return command.Help() },
	}
	root.AddCommand(
		vmCommand(),
		vmChildCommand(),
		hostCommand(),
		secretCommand(),
		envCommand(),
		daemonCommand(),
		daemonControlCommand(),
		doctorCommand(),
	)
	addUpgradePreflight(root)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return executeCommand(ctx, root)
}

func buildVersion() string {
	info, _ := debug.ReadBuildInfo()

	return resolveVersion(version, info)
}

// resolveVersion falls back to the module version that go install records.
func resolveVersion(linked string, info *debug.BuildInfo) string {
	if linked != "dev" || info == nil {
		return linked
	}

	if info.Main.Version == "" || info.Main.Version == "(devel)" {
		return linked
	}

	return info.Main.Version
}
