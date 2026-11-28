package config

import (
	"embed"
	"fmt"
	"slices"
	"strings"
)

//go:embed builtins/*.yaml
var builtinFiles embed.FS

var builtinPresetNames = []PresetName{"go", "npm", "pypi", "registries"}

// BuiltinPresetNames returns the names of the embedded egress presets.
func BuiltinPresetNames() []PresetName {
	return slices.Clone(builtinPresetNames)
}

// BuiltinPreset loads an embedded egress preset.
func BuiltinPreset(name PresetName) (*Document[PresetConfig], error) {
	if !slices.Contains(builtinPresetNames, name) {
		return nil, fmt.Errorf("built-in preset %q does not exist", name)
	}

	path := "builtins/" + string(name) + ".yaml"

	data, err := builtinFiles.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read built-in preset %q: %w", name, err)
	}

	return ParsePreset("builtin:"+strings.TrimPrefix(path, "builtins/"), data)
}

func isBuiltinPreset(name PresetName) bool {
	return slices.Contains(builtinPresetNames, name)
}
