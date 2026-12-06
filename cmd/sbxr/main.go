// Command sbxr manages isolated Docker host VMs.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"

	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/logging"
	"github.com/albertsko/sbxr/internal/proto/api"
)

// version is set by goreleaser through -ldflags.
var version = "dev"

var errUsage = localcli.NewError(api.ErrorCodeUsage, "usage")

type hiddenRunner func(args []string, stderr io.Writer) error

var registeredHiddenCommands = map[string]hiddenRunner{}

type globalFlags struct {
	json bool
	yes  bool
}

type commandDeps struct {
	input       io.Reader
	output      io.Writer
	errorOutput io.Writer
	environ     []string
	dirs        *paths.Dirs
	client      *localcli.Client
	installer   localcli.Installer
}

type reportedError struct {
	err error
}

func (e *reportedError) Error() string {
	return e.err.Error()
}

func (e *reportedError) Unwrap() error {
	return e.err
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	crash := setupCrashFile(logger)

	err := runWithIO(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	code := exitCode(err, os.Stderr)

	if crash != nil {
		err = removeEmptyCrashFile(crash)
		if err != nil {
			logger.Warn("crash file cleanup failed", logging.Err(err))
		}
	}

	os.Exit(code)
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
	return runWithIO(context.Background(), args, os.Stdin, stdout, stderr)
}

func runWithIO(
	ctx context.Context,
	args []string,
	input io.Reader,
	output, errorOutput io.Writer,
) error {
	if len(args) > 0 {
		switch args[0] {
		case "__vm":
			return runVM(args[1:], errorOutput)
		case "__netkeep":
			return runNetkeep(args[1:], errorOutput)
		default:
			if runner, ok := registeredHiddenCommands[args[0]]; ok {
				return runner(args[1:], errorOutput)
			}
		}
	}

	deps := &commandDeps{
		input:       input,
		output:      output,
		errorOutput: errorOutput,
		environ:     os.Environ(),
		dirs:        nil,
		client:      nil,
		installer:   newUnitInstaller(os.Environ()),
	}

	return runCommand(ctx, args, deps)
}

func runCommand(ctx context.Context, args []string, deps *commandDeps) error {
	root, flags := newRootCommand(deps)
	root.SetArgs(args)

	if _, _, err := root.Find(args); err != nil {
		err = localcli.WrapError(api.ErrorCodeUsage, "find command", err)
		localcli.WriteError(deps.errorOutput, jsonRequested(args), deps.environ, err)

		return &reportedError{err: err}
	}

	err := executeCommand(ctx, root, deps.environ, func(err error) {
		localcli.WriteError(deps.errorOutput, flags.json, deps.environ, err)
	})
	if err != nil {
		return &reportedError{err: err}
	}

	return nil
}

func jsonRequested(args []string) bool {
	for _, argument := range args {
		if argument == "--json" || argument == "--json=true" {
			return true
		}
	}

	return false
}

func newRootCommand(deps *commandDeps) (*cobra.Command, *globalFlags) {
	flags := &globalFlags{}
	//nolint:exhaustruct_v5 // Cobra commands intentionally set only behavior used by this command.
	root := &cobra.Command{
		Use:           "sbxr",
		Short:         "Run Docker in isolated host VMs",
		Version:       buildVersion(),
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          noArgs,
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) > 0 {
				return noArgs(command, args)
			}

			return command.Help()
		},
	}
	root.SetIn(deps.input)
	root.SetOut(deps.output)
	root.SetErr(deps.errorOutput)
	root.PersistentFlags().BoolVar(&flags.json, "json", false, "print machine-readable JSON")
	root.PersistentFlags().BoolVarP(&flags.yes, "yes", "y", false, "answer yes to confirmation prompts")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return localcli.WrapError(api.ErrorCodeUsage, "parse flags", err)
	})
	root.AddCommand(
		newInitCommand(deps, flags),
		newHostCommand(deps, flags),
		newEgressCommand(deps, flags),
		newCredCommand(deps, flags),
		newCACommand(deps, flags),
		newEnvCommand(deps, flags),
		newConfigCommand(deps, flags),
		newDaemonCommand(deps, flags),
		newDoctorCommand(deps, flags),
		newGuestCommand(deps, flags),
	)

	return root, flags
}

func noArgs(_ *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}

	return fmt.Errorf(
		"%w",
		localcli.NewError(api.ErrorCodeUsage, fmt.Sprintf("unexpected argument %q", args[0])),
	)
}

// registerHiddenCommand lets another cmd/sbxr file add a hidden process entry
// without changing the public command tree.
func registerHiddenCommand(name string, runner hiddenRunner) {
	if name == "" || runner == nil {
		panic("register hidden command: name and runner are required")
	}

	if _, exists := registeredHiddenCommands[name]; exists {
		panic("register hidden command: duplicate " + name)
	}

	registeredHiddenCommands[name] = runner
}

func (deps *commandDeps) directories() (paths.Dirs, error) {
	if deps.dirs != nil {
		return *deps.dirs, nil
	}

	dirs, err := paths.Resolve()
	if err != nil {
		return paths.Dirs{}, fmt.Errorf(
			"%w",
			localcli.WrapError(api.ErrorCodeConfigInvalid, "resolve sbxr directories", err),
		)
	}

	deps.dirs = &dirs

	return dirs, nil
}

func (deps *commandDeps) daemonClient() (*localcli.Client, error) {
	if deps.client != nil {
		return deps.client, nil
	}

	dirs, err := deps.directories()
	if err != nil {
		return nil, err
	}

	client, err := localcli.NewClientForDirs(dirs)
	if err != nil {
		return nil, fmt.Errorf(
			"%w",
			localcli.WrapError(api.ErrorCodeDaemonUnreachable, "configure daemon client", err),
		)
	}

	deps.client = client

	return client, nil
}

func exitCode(err error, stderr io.Writer) int {
	if err == nil {
		return int(api.ExitCodeOK)
	}

	var reported *reportedError
	if !errors.As(err, &reported) && !errors.Is(err, errUsage) {
		localcli.WriteError(stderr, false, os.Environ(), err)
	}

	return int(localcli.ExitCode(err))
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
