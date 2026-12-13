// Package cli presents the sbxr command line.
package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

// Runtime handles lifecycle commands and returns the guest exit code for exec and sh.
type Runtime func(context.Context, []string, io.Reader, io.Writer, io.Writer) (int, error)

// Run executes one command and reports errors to diag.
func Run(ctx context.Context, version string, run Runtime, args []string, in io.Reader, out, diag io.Writer) int {
	root := &cobra.Command{}
	root.Use = "sbxr"
	root.Short = "Manage persistent local microVMs from OCI images"
	root.Example = "  sbxr add dev --archive image.tar\n  sbxr start\n  sbxr exec -- cat /etc/os-release"
	root.Version = version
	root.SetVersionTemplate("{{.Version}}\n")
	root.CompletionOptions.DisableDefaultCmd = true
	root.SilenceUsage = true
	root.SilenceErrors = true
	root.SetIn(in)
	root.SetOut(out)
	root.SetErr(diag)
	root.SetArgs(append([]string{}, args...))
	root.AddCommand(newConfig(), newList(), newUse(), newStatus(), newLogs())

	var code int

	addRuntimeCommands(root, func(cmd *cobra.Command, rest []string) error {
		for _, arg := range rest {
			if arg == "--" {
				break
			}

			if arg == "--help" || arg == "-h" {
				return cmd.Help()
			}
		}

		var err error

		code, err = run(cmd.Context(), args, in, out, diag)

		return err
	})

	if err := root.ExecuteContext(ctx); err != nil {
		_, _ = fmt.Fprintf(diag, "sbxr: %v\n", err)

		if code == 0 {
			return 1
		}
	}

	return code
}

func addRuntimeCommands(root *cobra.Command, run func(*cobra.Command, []string) error) {
	for _, spec := range []struct{ use, short, example string }{
		{"doctor [--json]", "Check the host and runtime", "sbxr doctor"},
		{"add NAME [SOURCE] [--cpu N] [--mem SIZE] [--disk SIZE]", "Install an image as a stopped VM", "sbxr add dev --archive image.tar"},
		{"start [NAME] [--ssh-agent]", "Boot a VM", "sbxr start dev"},
		{"stop [NAME] [--force]", "Shut down a VM", "sbxr stop dev"},
		{"rm NAME", "Delete a stopped VM and its data", "sbxr rm dev"},
		{"exec [NAME] -- COMMAND [ARG ...]", "Run a command in a running VM", "sbxr exec dev -- cat /etc/os-release"},
		{"sh [NAME]", "Open a shell in a running VM", "sbxr sh dev"},
		{"cred add|ls|rm [NAME] [OPTIONS]", "Manage approved HTTPS credential providers", "sbxr cred ls dev --json"},
		{"export [NAME] FILE", "Back up a stopped VM", "sbxr export dev backup.tar.zst"},
		{"import FILE NEW_NAME", "Restore an offline backup", "sbxr import backup.tar.zst restored"},
		{"_owner", "", ""},
	} {
		cmd := &cobra.Command{}
		cmd.Use = spec.use
		cmd.Short = spec.short
		cmd.Example = "  " + spec.example
		cmd.Hidden = spec.use == "_owner"
		cmd.DisableFlagParsing = true
		cmd.DisableFlagsInUseLine = true
		cmd.RunE = run

		if cmd.Name() == "add" {
			cmd.Long = cmd.Short + ". Choose one source or omit it for the default image:\n" +
				"  --image REF, --from-registry REF, --from-docker REF, --from-podman REF, --archive FILE\n" +
				"Use --archive - to read from stdin. Sizes require M, G, MiB or GiB."
		}

		root.AddCommand(cmd)
	}
}
