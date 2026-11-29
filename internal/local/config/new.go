package config

import (
	"crypto/sha256"
	"fmt"
	"reflect"

	"go.yaml.in/yaml/v4"
)

// NewHostConfig returns the safe initial configuration for a new host VM.
func NewHostConfig() HostConfig {
	return HostConfig{
		Version:         CurrentVersion,
		CPUs:            nil,
		Memory:          nil,
		Disk:            nil,
		IdleTimeout:     nil,
		Shares:          nil,
		RegistryMirrors: nil,
		Presets:         []PresetName{"registries"},
		Egress:          nil,
		Ports:           nil,
		Credentials:     nil,
		CAKeyStore:      nil,
		CATrust:         nil,
	}
}

// NewGlobalDocument creates a validated global config document for path.
func NewGlobalDocument(path string, value GlobalConfig) (*Document[GlobalConfig], error) {
	return newDocument(path, value, ParseGlobal, GlobalKind)
}

// NewHostDocument creates a validated host config document for path.
func NewHostDocument(path string, value HostConfig) (*Document[HostConfig], error) {
	return newDocument(path, value, ParseHost, HostKind)
}

// NewPresetDocument creates a validated preset document for path.
func NewPresetDocument(path string, value PresetConfig) (*Document[PresetConfig], error) {
	return newDocument(path, value, ParsePreset, PresetKind)
}

func newDocument[T any](
	path string,
	value T,
	parse func(string, []byte) (*Document[T], error),
	kind FileKind,
) (*Document[T], error) {
	var node yaml.Node
	if err := node.Encode(value); err != nil {
		return nil, fmt.Errorf("encode new %s config: %w", kind, err)
	}

	documentNode := &yaml.Node{}
	documentNode.Kind = yaml.DocumentNode
	documentNode.Content = []*yaml.Node{&node}

	data, err := formatNewDocument(kind, documentNode, value)
	if err != nil {
		return nil, err
	}

	document, err := parse(path, data)
	if err != nil {
		return nil, err
	}

	document.raw = nil
	document.snapshot = &fileSnapshot{
		state: pathState{
			logical:    path,
			resolved:   path,
			identities: nil,
			exists:     false,
		},
		digest: [sha256.Size]byte{},
	}

	return document, nil
}

func formatNewDocument[T any](kind FileKind, node *yaml.Node, value T) ([]byte, error) {
	switch kind {
	case GlobalKind:
		return formatDocument(kind, node, reflect.TypeFor[GlobalConfig]())
	case HostKind:
		return formatDocument(kind, node, reflect.TypeFor[HostConfig]())
	case PresetKind:
		return formatDocument(kind, node, reflect.TypeFor[PresetConfig]())
	default:
		return nil, fmt.Errorf("unknown config kind %q for %T", kind, value)
	}
}
