package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Global stores config.yaml.
type Global struct {
	path string
}

// Hosts stores host VM config files.
type Hosts struct {
	dir       string
	protected []string
}

// Presets stores user egress preset files and exposes embedded presets.
type Presets struct {
	dir string
}

// NewGlobal returns the global config repository under configDir.
func NewGlobal(configDir string) Global {
	return Global{path: filepath.Join(configDir, "config.yaml")}
}

// NewHosts returns the host repository and excludes configDir plus protectedDirs from shares.
func NewHosts(configDir string, protectedDirs ...string) Hosts {
	protected := append([]string{configDir}, protectedDirs...)
	return Hosts{dir: filepath.Join(configDir, "hosts"), protected: protected}
}

// NewPresets returns the preset repository under configDir.
func NewPresets(configDir string) Presets {
	return Presets{dir: filepath.Join(configDir, "presets")}
}

// Load reads and validates config.yaml.
func (repository Global) Load(ctx context.Context) (*Document[GlobalConfig], error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("load global config: %w", err)
	}

	data, snapshot, err := readConfigFile(repository.path)
	if err != nil {
		return nil, err
	}

	document, err := ParseGlobal(repository.path, data)
	if err != nil {
		return nil, err
	}

	document.snapshot = snapshot

	return document, nil
}

// Write writes config.yaml or returns its unified diff when dryRun is true.
func (repository Global) Write(ctx context.Context, document *Document[GlobalConfig], dryRun bool) (string, error) {
	validated, err := parseNode(repository.path, document.Node, ParseGlobal)
	if err != nil {
		return "", err
	}

	data, err := FormatGlobal(validated)
	if err != nil {
		return "", err
	}

	inheritReadState(validated, document)

	diff, err := writeDocument(ctx, repository.path, validated, data, dryRun)
	if err != nil {
		return "", err
	}

	if !dryRun {
		*document = *validated
	}

	return diff, nil
}

// Load reads and validates one host config.
func (repository Hosts) Load(ctx context.Context, name HostName) (*Document[HostConfig], error) {
	if _, err := ParseHostName(string(name)); err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("load host config %q: %w", name, err)
	}

	path := filepath.Join(repository.dir, string(name)+".yaml")

	data, snapshot, err := readConfigFile(path)
	if err != nil {
		return nil, err
	}

	document, err := ParseHost(path, data)
	if err != nil {
		return nil, err
	}

	document.snapshot = snapshot

	protected := append(slices.Clone(repository.protected), snapshot.state.resolved)
	if err := ValidateShareExclusions(document.Value.Shares, protected...); err != nil {
		return nil, err
	}

	return document, nil
}

// Write writes one host config or returns its unified diff when dryRun is true.
func (repository Hosts) Write(
	ctx context.Context,
	name HostName,
	document *Document[HostConfig],
	dryRun bool,
) (string, error) {
	if _, err := ParseHostName(string(name)); err != nil {
		return "", err
	}

	path := filepath.Join(repository.dir, string(name)+".yaml")

	validated, err := parseNode(path, document.Node, ParseHost)
	if err != nil {
		return "", err
	}

	data, err := FormatHost(validated)
	if err != nil {
		return "", err
	}

	inheritReadState(validated, document)

	protected := slices.Clone(repository.protected)
	if document.snapshot != nil && document.snapshot.state.resolved != "" {
		protected = append(protected, document.snapshot.state.resolved)
	}

	if err := ValidateShareExclusions(validated.Value.Shares, protected...); err != nil {
		return "", err
	}

	diff, err := writeDocument(ctx, path, validated, data, dryRun)
	if err != nil {
		return "", err
	}

	if !dryRun {
		*document = *validated
	}

	return diff, nil
}

// Load reads and validates one user preset.
func (repository Presets) Load(ctx context.Context, name PresetName) (*Document[PresetConfig], error) {
	if _, err := ParsePresetName(string(name)); err != nil {
		return nil, err
	}

	if isBuiltinPreset(name) {
		return nil, fmt.Errorf(
			"user preset %q conflicts with a built-in preset; rename or remove %s",
			name,
			filepath.Join(repository.dir, string(name)+".yaml"),
		)
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("load preset %q: %w", name, err)
	}

	path := filepath.Join(repository.dir, string(name)+".yaml")

	data, snapshot, err := readConfigFile(path)
	if err != nil {
		return nil, err
	}

	document, err := ParsePreset(path, data)
	if err != nil {
		return nil, err
	}

	document.snapshot = snapshot

	return document, nil
}

// Builtin loads an embedded preset by name.
func (repository Presets) Builtin(name PresetName) (*Document[PresetConfig], error) {
	return BuiltinPreset(name)
}

// Names returns validated user preset names and rejects collisions with built-ins.
func (repository Presets) Names(ctx context.Context) ([]PresetName, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("list presets: %w", err)
	}

	entries, err := os.ReadDir(repository.dir)
	if err != nil {
		return nil, fmt.Errorf("list presets in %s: %w", repository.dir, err)
	}

	names := make([]PresetName, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}

		name, err := ParsePresetName(strings.TrimSuffix(entry.Name(), ".yaml"))
		if err != nil {
			return nil, fmt.Errorf("preset file %s: %w", filepath.Join(repository.dir, entry.Name()), err)
		}

		if isBuiltinPreset(name) {
			return nil, fmt.Errorf(
				"user preset %q conflicts with a built-in preset; rename or remove %s",
				name,
				filepath.Join(repository.dir, entry.Name()),
			)
		}

		if _, err := repository.Load(ctx, name); err != nil {
			return nil, err
		}

		names = append(names, name)
	}

	slices.Sort(names)

	return names, nil
}

// Write writes one user preset or returns its unified diff when dryRun is true.
func (repository Presets) Write(
	ctx context.Context,
	name PresetName,
	document *Document[PresetConfig],
	dryRun bool,
) (string, error) {
	if _, err := ParsePresetName(string(name)); err != nil {
		return "", err
	}

	if isBuiltinPreset(name) {
		return "", fmt.Errorf("user preset %q would conflict with a built-in preset", name)
	}

	path := filepath.Join(repository.dir, string(name)+".yaml")

	validated, err := parseNode(path, document.Node, ParsePreset)
	if err != nil {
		return "", err
	}

	data, err := FormatPreset(validated)
	if err != nil {
		return "", err
	}

	inheritReadState(validated, document)

	diff, err := writeDocument(ctx, path, validated, data, dryRun)
	if err != nil {
		return "", err
	}

	if !dryRun {
		*document = *validated
	}

	return diff, nil
}

func writeDocument[T any](
	ctx context.Context,
	path string,
	document *Document[T],
	data []byte,
	dryRun bool,
) (string, error) {
	diff := UnifiedDiff(path, document.raw, data)
	if dryRun {
		return diff, nil
	}

	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("write config %s: %w", path, err)
	}

	if document.Path != path {
		return "", fmt.Errorf("write config %s: document belongs to %s", path, document.Path)
	}

	if err := writeConfigFile(path, document.snapshot, document.raw, data); err != nil {
		return "", err
	}

	_, snapshot, err := readConfigFile(path)
	if err != nil {
		return "", fmt.Errorf("reload config %s after write: %w", path, err)
	}

	document.raw = data
	document.snapshot = snapshot

	return "", nil
}
