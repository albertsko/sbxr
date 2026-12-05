package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/proto/api"
)

type configPathOutput struct {
	Path string `json:"path"`
}

type configValidationOutput struct {
	Valid    bool            `json:"valid"`
	Files    []string        `json:"files"`
	Warnings []configWarning `json:"warnings"`
}

type configWarning struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Message string `json:"message"`
}

type configChangesOutput struct {
	Files []configChange `json:"files"`
}

type configChange struct {
	File    string `json:"file"`
	Changed bool   `json:"changed"`
	Diff    string `json:"diff,omitempty"`
}

type effectiveOutput struct {
	Host   string                    `json:"host"`
	Values map[string]effectiveValue `json:"values"`
}

type effectiveValue struct {
	Value  any             `json:"value"`
	Source effectiveSource `json:"source"`
}

type effectiveSource struct {
	Kind   config.SourceKind `json:"kind"`
	File   string            `json:"file,omitempty"`
	Line   int               `json:"line,omitempty"`
	Preset config.PresetName `json:"preset,omitempty"`
}

type configFile struct {
	Relative string
	Path     string
	Kind     config.FileKind
	Name     string
}

const (
	globalConfigFile = "config.yaml"
	generationHeader = "GENERATION"
	statusHeader     = "STATUS"
)

func newConfigCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "config",
		Short: "Inspect and edit sbxr configuration",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(
		newConfigPathCommand(deps, flags),
		newConfigEditCommand(deps, flags),
		newConfigValidateCommand(deps, flags),
		newConfigFormatCommand(deps, flags),
		newConfigShowCommand(deps, flags),
		newConfigStatusCommand(deps, flags),
		newConfigMigrateCommand(deps, flags),
	)

	return command
}

func newConfigPathCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "path",
		Short: "Print the configuration directory",
		Args:  exactArgs(0),
		RunE: func(_ *cobra.Command, _ []string) error {
			dirs, err := deps.directories()
			if err != nil {
				return err
			}

			result := configPathOutput{Path: dirs.Config}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Line(result.Path)
			})
		},
	}
}

func newConfigValidateCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "validate",
		Short: "Validate every configuration file",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			dirs, err := deps.directories()
			if err != nil {
				return err
			}

			files, err := discoverConfigFiles(dirs.Config)
			if err != nil {
				return configError("discover config files", err)
			}

			result := configValidationOutput{
				Valid:    true,
				Files:    make([]string, 0, len(files)),
				Warnings: nil,
			}
			for _, file := range files {
				_, warnings, err := canonicalConfig(command.Context(), dirs, file)
				if err != nil {
					return configError("validate "+file.Relative, err)
				}

				result.Files = append(result.Files, file.Relative)
				for _, warning := range warnings {
					result.Warnings = append(result.Warnings, configWarning{
						File:    warning.Position.File,
						Line:    warning.Position.Line,
						Column:  warning.Position.Column,
						Message: warning.Message,
					})
				}
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				rows := make([][]string, 0, len(result.Files))
				for _, file := range result.Files {
					rows = append(rows, []string{file, "valid"})
				}

				if err := display.Table([]string{"FILE", statusHeader}, rows); err != nil {
					return fmt.Errorf("render config validation: %w", err)
				}

				for _, warning := range result.Warnings {
					if err := display.Line(fmt.Sprintf(
						"warning: %s:%d:%d: %s",
						warning.File,
						warning.Line,
						warning.Column,
						warning.Message,
					)); err != nil {
						return fmt.Errorf("render config warning: %w", err)
					}
				}

				return nil
			})
		},
	}
}

func newConfigFormatCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var check bool

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "fmt",
		Short: "Format every configuration file",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			return runConfigFormat(command.Context(), deps, flags, check)
		},
	}
	command.Flags().BoolVar(&check, "check", false, "check formatting without changing files")

	return command
}

func runConfigFormat(
	ctx context.Context,
	deps *commandDeps,
	flags *globalFlags,
	check bool,
) error {
	dirs, err := deps.directories()
	if err != nil {
		return err
	}

	files, err := discoverConfigFiles(dirs.Config)
	if err != nil {
		return configError("discover config files", err)
	}

	changes := make([]configChange, 0, len(files))
	for _, file := range files {
		original, err := os.ReadFile(file.Path)
		if err != nil {
			return configError("read "+file.Relative, err)
		}

		formatted, _, err := canonicalConfig(ctx, dirs, file)
		if err != nil {
			return configError("format "+file.Relative, err)
		}

		changed := !bytes.Equal(original, formatted)

		change := configChange{File: file.Relative, Changed: changed, Diff: ""}
		if changed && !check {
			result, err := writeConfig(ctx, deps, file.Relative, original, formatted)
			if err != nil {
				return fmt.Errorf("write formatted config %s: %w", file.Relative, err)
			}

			change.Changed = result.Changed
			change.Diff = result.Diff
		}

		changes = append(changes, change)
	}

	if check {
		unformatted := make([]string, 0)

		for _, change := range changes {
			if change.Changed {
				unformatted = append(unformatted, change.File)
			}
		}

		if len(unformatted) > 0 {
			return configError(
				"configuration is not formatted: "+strings.Join(unformatted, ", "),
				nil,
			)
		}
	}

	result := configChangesOutput{Files: changes}

	return renderConfigChanges(deps, flags, result, "formatted")
}

func newConfigEditCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var editor string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "edit [file]",
		Short: "Edit a private temporary copy and apply it through the daemon",
		Args:  maximumOneArg,
		RunE: func(command *cobra.Command, args []string) error {
			relative := globalConfigFile
			if len(args) > 0 {
				relative = args[0]
			}

			return runConfigEdit(command.Context(), deps, flags, relative, editor)
		},
	}
	command.Flags().StringVar(&editor, "editor", "", "editor command (defaults to VISUAL or EDITOR)")

	return command
}

func runConfigEdit(
	ctx context.Context,
	deps *commandDeps,
	flags *globalFlags,
	relative, editor string,
) error {
	dirs, err := deps.directories()
	if err != nil {
		return err
	}

	file, err := configFileFor(dirs.Config, relative)
	if err != nil {
		return usageError(err.Error())
	}

	original, err := os.ReadFile(file.Path)
	if err != nil {
		return configError("read "+file.Relative, err)
	}

	if editor == "" {
		editor = environmentValue(deps.environ, "VISUAL")
	}

	if editor == "" {
		editor = environmentValue(deps.environ, "EDITOR")
	}

	if editor == "" {
		return usageError("--editor is required when VISUAL and EDITOR are unset")
	}

	tempDir, err := os.MkdirTemp("", "sbxr-edit-*")
	if err != nil {
		return commandError(api.ErrorCodeAssertionFailure, "create private edit directory", err)
	}
	defer func() {
		_ = os.RemoveAll(tempDir)
	}()

	tempPath := filepath.Join(tempDir, filepath.Base(file.Path))
	//nolint:gosec // tempPath is a basename inside a newly created private directory.
	if err := os.WriteFile(
		tempPath,
		original,
		0o600,
	); err != nil {
		return commandError(api.ErrorCodeAssertionFailure, "create private edit copy", err)
	}

	arguments := strings.Fields(editor)
	if len(arguments) == 0 {
		return usageError("--editor must name an executable")
	}

	process := exec.CommandContext( //nolint:gosec // The user explicitly selects the editor command.
		ctx,
		arguments[0],
		append(arguments[1:], tempPath)...,
	)
	process.Stdin = deps.input
	process.Stdout = deps.output

	process.Stderr = deps.errorOutput
	if err := process.Run(); err != nil {
		return usageError("editor failed: " + err.Error())
	}

	edited, err := os.ReadFile(tempPath)
	if err != nil {
		return commandError(api.ErrorCodeAssertionFailure, "read private edit copy", err)
	}

	if _, err := canonicalConfigContent(dirs, file, edited); err != nil {
		return configError("validate edited "+file.Relative, err)
	}

	result, err := writeConfig(ctx, deps, file.Relative, original, edited)
	if err != nil {
		return fmt.Errorf("apply edited config %s: %w", file.Relative, err)
	}

	output := configChangesOutput{Files: []configChange{{
		File:    file.Relative,
		Changed: result.Changed,
		Diff:    result.Diff,
	}}}

	return renderConfigChanges(deps, flags, output, "updated")
}

func newConfigShowCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var (
		effective bool
		hostFlag  string
	)

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "show",
		Short: "Show source-attributed effective configuration",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			if !effective {
				return usageError("config show requires --effective")
			}

			name, err := resolveHostName(command.Context(), deps, hostFlag, nil)
			if err != nil {
				return err
			}

			result, rows, err := effectiveConfig(command.Context(), deps, name)
			if err != nil {
				return err
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Table([]string{"KEY", "VALUE", "SOURCE"}, rows)
			})
		},
	}
	command.Flags().BoolVar(&effective, "effective", false, "merge defaults, host config, and presets")
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}

func newConfigStatusCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "status",
		Short: "Show applied configuration status for every host VM",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.ConfigStatusResult
			if err := client.Call(
				command.Context(),
				api.MethodConfigStatus,
				api.ConfigStatusRequest{},
				&result,
			); err != nil {
				return fmt.Errorf("get config status: %w", err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				rows := make([][]string, 0, len(result.Hosts))
				for _, host := range result.Hosts {
					rows = append(rows, []string{host.Name, host.Status.String(), host.Error})
				}

				if err := display.Table([]string{"HOST", statusHeader, "ERROR"}, rows); err != nil {
					return fmt.Errorf("render config status: %w", err)
				}

				for _, host := range result.Hosts {
					for _, warning := range host.Warnings {
						if err := display.Line("warning: host " + host.Name + ": " + warning); err != nil {
							return fmt.Errorf("render config warning: %w", err)
						}
					}
				}

				return nil
			})
		},
	}
}

func newConfigMigrateCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	return &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "migrate",
		Short: "Migrate every configuration file to the current version",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			return runConfigMigrate(command.Context(), deps, flags)
		},
	}
}

func runConfigMigrate(
	ctx context.Context,
	deps *commandDeps,
	flags *globalFlags,
) error {
	dirs, err := deps.directories()
	if err != nil {
		return err
	}

	files, err := discoverConfigFiles(dirs.Config)
	if err != nil {
		return configError("discover config files", err)
	}

	changes := make([]configChange, 0, len(files))
	for _, file := range files {
		original, err := os.ReadFile(file.Path)
		if err != nil {
			return configError("read "+file.Relative, err)
		}

		var node yaml.Node
		if err := yaml.Load(original, &node); err != nil {
			return configError("parse "+file.Relative+" for migration", err)
		}

		changed, err := config.MigrateNode(&node)
		if err != nil {
			return configError("migrate "+file.Relative, err)
		}

		change := configChange{File: file.Relative, Changed: changed, Diff: ""}
		if changed {
			migrated, err := yaml.Dump(&node, yaml.WithIndent(2))
			if err != nil {
				return configError("encode migrated "+file.Relative, err)
			}

			formatted, err := canonicalConfigContent(dirs, file, migrated)
			if err != nil {
				return configError("validate migrated "+file.Relative, err)
			}

			result, err := writeConfig(ctx, deps, file.Relative, original, formatted)
			if err != nil {
				return fmt.Errorf("write migrated config %s: %w", file.Relative, err)
			}

			change.Changed = result.Changed
			change.Diff = result.Diff
		}

		changes = append(changes, change)
	}

	return renderConfigChanges(
		deps,
		flags,
		configChangesOutput{Files: changes},
		"migrated",
	)
}

func renderConfigChanges(
	deps *commandDeps,
	flags *globalFlags,
	result configChangesOutput,
	verb string,
) error {
	return renderData(deps, flags, result, func(display localcli.Renderer) error {
		rows := make([][]string, 0, len(result.Files))
		for _, file := range result.Files {
			status := "unchanged"
			if file.Changed {
				status = verb
			}

			rows = append(rows, []string{file.File, status})
		}

		return display.Table([]string{"FILE", statusHeader}, rows)
	})
}

func discoverConfigFiles(configDir string) ([]configFile, error) {
	files := []configFile{{
		Relative: globalConfigFile,
		Path:     filepath.Join(configDir, globalConfigFile),
		Kind:     config.GlobalKind,
		Name:     "",
	}}

	if _, err := os.Stat(files[0].Path); err != nil {
		return nil, fmt.Errorf("inspect %s: %w", files[0].Path, err)
	}

	for _, kind := range []config.FileKind{config.HostKind, config.PresetKind} {
		dir := filepath.Join(configDir, string(kind)+"s")
		if kind == config.HostKind {
			dir = filepath.Join(configDir, "hosts")
		}

		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("read %s: %w", dir, err)
		}

		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".yaml" {
				continue
			}

			relative, err := filepath.Rel(configDir, filepath.Join(dir, entry.Name()))
			if err != nil {
				return nil, fmt.Errorf("resolve config path %s: %w", entry.Name(), err)
			}

			files = append(files, configFile{
				Relative: filepath.ToSlash(relative),
				Path:     filepath.Join(dir, entry.Name()),
				Kind:     kind,
				Name:     strings.TrimSuffix(entry.Name(), ".yaml"),
			})
		}
	}

	slices.SortFunc(files, func(left, right configFile) int {
		return strings.Compare(left.Relative, right.Relative)
	})

	return files, nil
}

func configFileFor(configDir, relative string) (configFile, error) {
	cleaned := filepath.ToSlash(filepath.Clean(relative))
	if cleaned == globalConfigFile {
		return configFile{
			Relative: cleaned,
			Path:     filepath.Join(configDir, globalConfigFile),
			Kind:     config.GlobalKind,
			Name:     "",
		}, nil
	}

	parts := strings.Split(cleaned, "/")
	if len(parts) != 2 || filepath.Ext(parts[1]) != ".yaml" {
		return configFile{}, fmt.Errorf(
			"config file must be config.yaml, hosts/<name>.yaml, or presets/<name>.yaml",
		)
	}

	name := strings.TrimSuffix(parts[1], ".yaml")

	var kind config.FileKind

	switch parts[0] {
	case "hosts":
		if _, err := config.ParseHostName(name); err != nil {
			return configFile{}, fmt.Errorf("parse host config name: %w", err)
		}

		kind = config.HostKind
	case "presets":
		if _, err := config.ParsePresetName(name); err != nil {
			return configFile{}, fmt.Errorf("parse preset config name: %w", err)
		}

		kind = config.PresetKind
	default:
		return configFile{}, fmt.Errorf(
			"config file must be config.yaml, hosts/<name>.yaml, or presets/<name>.yaml",
		)
	}

	return configFile{
		Relative: cleaned,
		Path:     filepath.Join(configDir, filepath.FromSlash(cleaned)),
		Kind:     kind,
		Name:     name,
	}, nil
}

func canonicalConfig(
	ctx context.Context,
	dirs paths.Dirs,
	file configFile,
) ([]byte, []config.Warning, error) {
	switch file.Kind {
	case config.GlobalKind:
		document, err := config.NewGlobal(dirs.Config).Load(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("load global config: %w", err)
		}

		formatted, err := config.FormatGlobal(document)
		if err != nil {
			return nil, nil, fmt.Errorf("format global config: %w", err)
		}

		return formatted, document.Warnings, nil
	case config.HostKind:
		name, err := config.ParseHostName(file.Name)
		if err != nil {
			return nil, nil, fmt.Errorf("parse host name: %w", err)
		}

		document, err := config.NewHosts(
			dirs.Config,
			dirs.State,
			dirs.Cache,
			dirs.Runtime,
		).Load(ctx, name)
		if err != nil {
			return nil, nil, fmt.Errorf("load host config: %w", err)
		}

		formatted, err := config.FormatHost(document)
		if err != nil {
			return nil, nil, fmt.Errorf("format host config: %w", err)
		}

		return formatted, document.Warnings, nil
	case config.PresetKind:
		name, err := config.ParsePresetName(file.Name)
		if err != nil {
			return nil, nil, fmt.Errorf("parse preset name: %w", err)
		}

		document, err := config.NewPresets(dirs.Config).Load(ctx, name)
		if err != nil {
			return nil, nil, fmt.Errorf("load preset config: %w", err)
		}

		formatted, err := config.FormatPreset(document)
		if err != nil {
			return nil, nil, fmt.Errorf("format preset config: %w", err)
		}

		return formatted, document.Warnings, nil
	default:
		return nil, nil, fmt.Errorf("unknown config kind %q", file.Kind)
	}
}

func canonicalConfigContent(dirs paths.Dirs, file configFile, content []byte) ([]byte, error) {
	switch file.Kind {
	case config.GlobalKind:
		document, err := config.ParseGlobal(file.Path, content)
		if err != nil {
			return nil, fmt.Errorf("parse global config: %w", err)
		}

		formatted, err := config.FormatGlobal(document)
		if err != nil {
			return nil, fmt.Errorf("format global config: %w", err)
		}

		return formatted, nil
	case config.HostKind:
		document, err := config.ParseHost(file.Path, content)
		if err != nil {
			return nil, fmt.Errorf("parse host config: %w", err)
		}

		if err := config.ValidateShareExclusions(
			document.Value.Shares,
			dirs.Config,
			dirs.State,
			dirs.Cache,
			dirs.Runtime,
			file.Path,
		); err != nil {
			return nil, fmt.Errorf("validate host config shares: %w", err)
		}

		formatted, err := config.FormatHost(document)
		if err != nil {
			return nil, fmt.Errorf("format host config: %w", err)
		}

		return formatted, nil
	case config.PresetKind:
		name := config.PresetName(file.Name)
		if slices.Contains(config.BuiltinPresetNames(), name) {
			return nil, fmt.Errorf("user preset %q conflicts with a built-in preset", name)
		}

		document, err := config.ParsePreset(file.Path, content)
		if err != nil {
			return nil, fmt.Errorf("parse preset config: %w", err)
		}

		formatted, err := config.FormatPreset(document)
		if err != nil {
			return nil, fmt.Errorf("format preset config: %w", err)
		}

		return formatted, nil
	default:
		return nil, fmt.Errorf("unknown config kind %q", file.Kind)
	}
}

func writeConfig(
	ctx context.Context,
	deps *commandDeps,
	relative string,
	original, content []byte,
) (api.ConfigWriteResult, error) {
	client, err := deps.daemonClient()
	if err != nil {
		return api.ConfigWriteResult{}, err
	}

	digest := sha256.Sum256(original)
	request := api.ConfigWriteRequest{
		File:           relative,
		Content:        string(content),
		ExpectedSHA256: hex.EncodeToString(digest[:]),
		DryRun:         false,
	}

	var result api.ConfigWriteResult
	if err := client.Call(ctx, api.MethodConfigWrite, request, &result); err != nil {
		return api.ConfigWriteResult{}, fmt.Errorf("call Config.Write for %s: %w", relative, err)
	}

	return result, nil
}

func effectiveConfig(
	ctx context.Context,
	deps *commandDeps,
	name config.HostName,
) (effectiveOutput, [][]string, error) {
	dirs, err := deps.directories()
	if err != nil {
		return effectiveOutput{}, nil, err
	}

	global, err := config.NewGlobal(dirs.Config).Load(ctx)
	if err != nil {
		return effectiveOutput{}, nil, configError("load global config", err)
	}

	host, err := config.NewHosts(
		dirs.Config,
		dirs.State,
		dirs.Cache,
		dirs.Runtime,
	).Load(ctx, name)
	if err != nil {
		return effectiveOutput{}, nil, configError("load host config "+string(name), err)
	}

	presets := make(map[config.PresetName]*config.Document[config.PresetConfig], len(host.Value.Presets))
	builtinNames := config.BuiltinPresetNames()

	for _, presetName := range host.Value.Presets {
		var preset *config.Document[config.PresetConfig]

		if slices.Contains(builtinNames, presetName) {
			preset, err = config.BuiltinPreset(presetName)
		} else {
			preset, err = config.NewPresets(dirs.Config).Load(ctx, presetName)
		}

		if err != nil {
			return effectiveOutput{}, nil, configError("load preset "+string(presetName), err)
		}

		presets[presetName] = preset
	}

	effective, err := config.ResolveEffective(global, host, presets)
	if err != nil {
		return effectiveOutput{}, nil, configError("resolve effective config", err)
	}

	values := map[string]effectiveValue{
		"ca_key_store":    attributedValue(effective.CAKeyStore),
		"ca_trust.inject": attributedValue(effective.CATrustInject),
		"cpus":            attributedValue(effective.CPUs),
		"credentials":     attributedValue(effective.Credentials),
		"disk":            attributedValue(effective.Disk),
		"idle_timeout":    attributedValue(effective.IdleTimeout),
		"memory":          attributedValue(effective.Memory),
		"ports.allow":     attributedValue(effective.Ports.Allow),
		"ports.deny":      attributedValue(effective.Ports.Deny),
		"presets":         attributedValue(effective.Presets),
		"registry_mirrors": attributedValue(
			effective.RegistryMirrors,
		),
		"shares": attributedValue(effective.Shares),
	}

	allowRules := make([]effectiveValue, 0, len(effective.Egress.Allow))
	for _, rule := range effective.Egress.Allow {
		allowRules = append(allowRules, attributedValue(rule))
	}

	values["egress.allow"] = effectiveValue{
		Value:  allowRules,
		Source: effectiveSource{Kind: config.SourceDefault, File: "", Line: 0, Preset: ""},
	}

	denyRules := make([]effectiveValue, 0, len(effective.Egress.Deny))
	for _, rule := range effective.Egress.Deny {
		denyRules = append(denyRules, attributedValue(rule))
	}

	values["egress.deny"] = effectiveValue{
		Value:  denyRules,
		Source: effectiveSource{Kind: config.SourceDefault, File: "", Line: 0, Preset: ""},
	}

	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}

	slices.Sort(keys)

	rows := make([][]string, 0, len(keys))
	for _, key := range keys {
		value := values[key]
		rows = append(rows, []string{
			key,
			formatEffectiveValue(value.Value),
			formatSource(value.Source),
		})
	}

	return effectiveOutput{Host: string(name), Values: values}, rows, nil
}

func attributedValue[T any](value config.Attributed[T]) effectiveValue {
	return effectiveValue{
		Value: value.Value,
		Source: effectiveSource{
			Kind:   value.Source.Kind,
			File:   value.Source.File,
			Line:   value.Source.Line,
			Preset: value.Source.Preset,
		},
	}
}

func formatEffectiveValue(value any) string {
	switch typed := value.(type) {
	case []config.Credential:
		return strconv.Itoa(len(typed)) + " rule(s)"
	case []config.Share:
		return strconv.Itoa(len(typed)) + " share(s)"
	default:
		return fmt.Sprint(value)
	}
}

func formatSource(source effectiveSource) string {
	switch source.Kind {
	case config.SourceDefault:
		return "default"
	case config.SourceFile:
		return source.File + ":" + strconv.Itoa(source.Line)
	case config.SourcePreset:
		return "preset " + string(source.Preset) + " (" + source.File + ":" + strconv.Itoa(source.Line) + ")"
	default:
		return string(source.Kind)
	}
}
