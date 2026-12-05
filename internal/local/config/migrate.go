package config

import (
	"fmt"
	"strconv"

	"go.yaml.in/yaml/v4"
)

type migration func(*yaml.Node) error

var migrations = map[Version]migration{}

// MigrateNode applies ordered node-to-node migrations and returns whether the tree changed.
func MigrateNode(document *yaml.Node) (bool, error) {
	versionNode, err := mappingValue(document, "version")
	if err != nil {
		return false, err
	}

	versionNumber, err := strconv.ParseUint(versionNode.Value, 10, 32)
	if err != nil {
		return false, fmt.Errorf("parse config version %q: %w", versionNode.Value, err)
	}

	version := Version(versionNumber)
	if version > CurrentVersion {
		return false, fmt.Errorf(
			"config version %d is newer than supported version %d; upgrade sbxr",
			version,
			CurrentVersion,
		)
	}

	changed := false

	for version < CurrentVersion {
		transform, ok := migrations[version]
		if !ok {
			return false, fmt.Errorf("no migration from config version %d", version)
		}

		if err := transform(document); err != nil {
			return false, fmt.Errorf("migrate config version %d: %w", version, err)
		}

		version++
		versionNode.Value = strconv.FormatUint(uint64(version), 10)
		changed = true
	}

	return changed, nil
}

func mappingValue(document *yaml.Node, name string) (*yaml.Node, error) {
	if document == nil || document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
		return nil, fmt.Errorf("config must contain one YAML document")
	}

	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("config document must be a mapping")
	}

	for index := 0; index < len(root.Content); index += 2 {
		if root.Content[index].Value == name {
			return root.Content[index+1], nil
		}
	}

	return nil, fmt.Errorf("config key %q is required", name)
}
