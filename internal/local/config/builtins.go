package config

import (
	"embed"
	"fmt"
	"slices"
	"strings"
)

//go:embed builtins/*.yaml
var builtinFiles embed.FS

// Built-in endpoints were checked against these official sources on 2026-11-29:
// - Docker: https://docs.docker.com/desktop/enterprise/allow-list/
// - GHCR:
// https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry
// - Quay: https://quay.io/v2/ (official registry API blob redirects)
// - Google: https://cloud.google.com/artifact-registry/docs/docker/pushing-and-pulling and /repositories/repo-locations
// - ECR Public: https://docs.aws.amazon.com/AmazonECR/latest/public/public-registries.html
// and its official registry API
// - MCR: https://github.com/microsoft/containerregistry/blob/main/docs/client-firewall-rules.md
// - npm: https://docs.npmjs.com/cli/v11/using-npm/registry
// - PyPI: https://packaging.python.org/en/latest/specifications/simple-repository-api/ and the official API's file URLs
// - Go: https://proxy.golang.org/
//
// MCR is the only wildcard. Its official firewall document requires the
// region-selected blob endpoint pattern *.data.mcr.microsoft.com.
var builtinPresetNames = []PresetName{"goproxy", "npm", "pypi", "registries"}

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
