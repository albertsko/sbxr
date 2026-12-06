package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const listCommandUse = "list"

func commandError(code api.ErrorCode, message string, err error) error {
	if err == nil {
		return fmt.Errorf("%w", localcli.NewError(code, message))
	}

	return fmt.Errorf("%w", localcli.WrapError(code, message, err))
}

func usageError(message string) error {
	return commandError(api.ErrorCodeUsage, message, nil)
}

func configError(message string, err error) error {
	return commandError(api.ErrorCodeConfigInvalid, message, err)
}

func exactArgs(count int) cobra.PositionalArgs {
	return func(command *cobra.Command, args []string) error {
		if len(args) == count {
			return nil
		}

		return usageError(fmt.Sprintf(
			"%s accepts %d argument(s), received %d",
			command.CommandPath(),
			count,
			len(args),
		))
	}
}

func maximumOneArg(command *cobra.Command, args []string) error {
	const count = 1

	if len(args) <= count {
		return nil
	}

	return usageError(fmt.Sprintf(
		"%s accepts at most %d argument(s), received %d",
		command.CommandPath(),
		count,
		len(args),
	))
}

func renderer(deps *commandDeps, flags *globalFlags) localcli.Renderer {
	return localcli.NewRenderer(deps.output, flags.json, deps.environ)
}

func renderData(
	deps *commandDeps,
	flags *globalFlags,
	value any,
	human func(localcli.Renderer) error,
) error {
	display := renderer(deps, flags)
	if display.JSON() {
		if err := display.Data(value); err != nil {
			return fmt.Errorf("render JSON output: %w", err)
		}

		return nil
	}

	if err := human(display); err != nil {
		return fmt.Errorf("render human output: %w", err)
	}

	return nil
}

func confirm(
	deps *commandDeps,
	flags *globalFlags,
	prompt, requiredFlag string,
) (bool, error) {
	confirmed, err := localcli.Confirm(localcli.ConfirmOptions{
		Input:         deps.input,
		ErrorOutput:   deps.errorOutput,
		Prompt:        prompt,
		RequiredFlag:  requiredFlag,
		Yes:           flags.yes,
		JSON:          flags.json,
		CI:            environmentPresent(deps.environ, "CI"),
		InputTerminal: localcli.IsTerminal(deps.input),
		ErrorTerminal: localcli.IsTerminal(deps.errorOutput),
	})
	if err != nil {
		return false, fmt.Errorf("confirm command: %w", err)
	}

	return confirmed, nil
}

func environmentPresent(environ []string, name string) bool {
	prefix := name + "="
	for _, entry := range environ {
		if entry == name || strings.HasPrefix(entry, prefix) {
			return true
		}
	}

	return false
}

func resolveHostName(
	ctx context.Context,
	deps *commandDeps,
	flagValue string,
	args []string,
) (config.HostName, error) {
	if flagValue != "" && len(args) > 0 {
		return "", usageError("use either the host argument or --host, not both")
	}

	name := flagValue
	if len(args) > 0 {
		name = args[0]
	}

	if name != "" {
		hostName, err := config.ParseHostName(name)
		if err != nil {
			return "", usageError(err.Error())
		}

		return hostName, nil
	}

	dirs, err := deps.directories()
	if err != nil {
		return "", err
	}

	document, err := config.NewGlobal(dirs.Config).Load(ctx)
	if err != nil {
		return "", configError("load default host", err)
	}

	if document.Value.DefaultHost == nil {
		return "", usageError("no default host is configured; pass --host <name>")
	}

	return *document.Value.DefaultHost, nil
}

func totalResidentMemory(host api.Host) uint64 {
	var total uint64
	for _, process := range host.Processes {
		total += process.ResidentMemoryBytes
	}

	return total
}

func humanBytes(value uint64) string {
	const unit = uint64(1024)

	if value < unit {
		return strconv.FormatUint(value, 10) + " B"
	}

	divisor := unit
	suffix := "KiB"

	for _, candidate := range []string{"MiB", "GiB", "TiB"} {
		if value < divisor*unit {
			break
		}

		divisor *= unit
		suffix = candidate
	}

	return fmt.Sprintf("%.1f %s", float64(value)/float64(divisor), suffix)
}

func hostPorts(host api.Host) string {
	if len(host.PublishedPorts) == 0 {
		return "-"
	}

	ports := make([]string, 0, len(host.PublishedPorts))
	for _, published := range host.PublishedPorts {
		ports = append(ports, fmt.Sprintf(
			"%s:%d->%d",
			published.Protocol,
			published.HostPort,
			published.ContainerPort,
		))
	}

	return strings.Join(ports, ",")
}

func hostRows(hosts []api.Host) [][]string {
	rows := make([][]string, 0, len(hosts))
	for _, host := range hosts {
		status := host.State.String()
		if host.Failure != "" {
			status += ": " + host.Failure
		}

		rows = append(rows, []string{
			host.Name,
			status,
			host.ConfigStatus.String(),
			hostPorts(host),
			humanBytes(totalResidentMemory(host)),
		})
	}

	return rows
}

func executablePath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find running executable: %w", err)
	}

	return filepath.Clean(path), nil
}
