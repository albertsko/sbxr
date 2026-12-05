// Package config loads, validates, merges, and safely writes sbxr configuration.
package config

import (
	"fmt"

	"go.yaml.in/yaml/v4"
)

const (
	CurrentVersion Version = 1 // CurrentVersion is the newest config file version supported by this build.
)

// Version identifies a config file format.
type Version uint

// HostName identifies a host VM.
type HostName string

// PresetName identifies an egress preset.
type PresetName string

// CredentialName identifies a credential rule.
type CredentialName string

// CPUCount is the number of virtual CPUs assigned to a host VM.
type CPUCount uint8

// ByteSize is a base-2 byte size such as "2GiB".
type ByteSize string

// Duration is a Go duration such as "15m" or "5s".
type Duration string

// ShareMode controls whether a host path is shared read-only or read-write.
type ShareMode string

const (
	ShareReadOnly  ShareMode = "ro" // ShareReadOnly mounts a share read-only.
	ShareReadWrite ShareMode = "rw" // ShareReadWrite mounts a share read-write.
)

// CAKeyStore selects storage for a host VM's private CA key.
type CAKeyStore string

const (
	CAKeyStoreFile CAKeyStore = "file" // CAKeyStoreFile stores the private key in the sbxr state directory.
	// CAKeyStoreKeychain stores the private key in the operating system's keychain.
	CAKeyStoreKeychain CAKeyStore = "keychain"
)

// PortRange is one port or an inclusive range such as "1024-65535".
type PortRange string

// EgressRule is a domain, wildcard domain, IP address, or CIDR prefix.
type EgressRule string

// DNSUpstream is one IP:port resolver endpoint.
type DNSUpstream string

// GlobalConfig is the typed representation of config.yaml.
type GlobalConfig struct {
	Version     Version    `yaml:"version" jsonschema:"required,enum=1" jsonschema_extras:"x-sbxr-apply=control"`
	DefaultHost *HostName  `yaml:"default_host,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
	Defaults    *Defaults  `yaml:"defaults,omitempty" jsonschema_extras:"x-sbxr-apply=mixed"`
	DNS         *DNSConfig `yaml:"dns,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
}

// Defaults contains values inherited by host VM files.
type Defaults struct {
	CPUs *CPUCount `yaml:"cpus,omitempty" jsonschema:"minimum=1,maximum=255" jsonschema_extras:"x-sbxr-apply=restart"`

	//nolint:lll // Go struct tags cannot be concatenated or contain newlines between keys.
	Memory *ByteSize `yaml:"memory,omitempty" jsonschema:"pattern=^[1-9][0-9]*(KiB|MiB|GiB|TiB)$" jsonschema_extras:"x-sbxr-apply=restart"`

	//nolint:lll // Go struct tags cannot be concatenated or contain newlines between keys.
	DiskCap *ByteSize `yaml:"disk_cap,omitempty" jsonschema:"pattern=^[1-9][0-9]*(KiB|MiB|GiB|TiB)$" jsonschema_extras:"x-sbxr-apply=restart"`

	IdleTimeout     *Duration      `yaml:"idle_timeout,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
	RegistryMirrors []string       `yaml:"registry_mirrors,omitempty" jsonschema_extras:"x-sbxr-apply=restart"`
	CATrust         *CATrustConfig `yaml:"ca_trust,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
}

// HostConfig is the typed representation of hosts/<name>.yaml.
type HostConfig struct {
	Version Version `yaml:"version" jsonschema:"required,enum=1" jsonschema_extras:"x-sbxr-apply=control"`

	CPUs *CPUCount `yaml:"cpus,omitempty" jsonschema:"minimum=1,maximum=255" jsonschema_extras:"x-sbxr-apply=restart"`

	//nolint:lll // Go struct tags cannot be concatenated or contain newlines between keys.
	Memory *ByteSize `yaml:"memory,omitempty" jsonschema:"pattern=^[1-9][0-9]*(KiB|MiB|GiB|TiB)$" jsonschema_extras:"x-sbxr-apply=restart"`

	//nolint:lll // Go struct tags cannot be concatenated or contain newlines between keys.
	Disk *ByteSize `yaml:"disk,omitempty" jsonschema:"pattern=^[1-9][0-9]*(KiB|MiB|GiB|TiB)$" jsonschema_extras:"x-sbxr-apply=restart"`

	IdleTimeout     *Duration     `yaml:"idle_timeout,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
	Shares          []Share       `yaml:"shares,omitempty" jsonschema_extras:"x-sbxr-apply=restart"`
	RegistryMirrors []string      `yaml:"registry_mirrors,omitempty" jsonschema_extras:"x-sbxr-apply=restart"`
	Presets         []PresetName  `yaml:"presets,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
	Egress          *EgressPolicy `yaml:"egress,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
	Ports           *PortPolicy   `yaml:"ports,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
	Credentials     []Credential  `yaml:"credentials,omitempty" jsonschema_extras:"x-sbxr-apply=live"`

	//nolint:lll // Go struct tags cannot be concatenated or contain newlines between keys.
	CAKeyStore *CAKeyStore `yaml:"ca_key_store,omitempty" jsonschema:"enum=file,enum=keychain" jsonschema_extras:"x-sbxr-apply=restart"`

	CATrust *CATrustConfig `yaml:"ca_trust,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
}

// PresetConfig is the typed representation of presets/<name>.yaml.
type PresetConfig struct {
	Version Version       `yaml:"version" jsonschema:"required,enum=1" jsonschema_extras:"x-sbxr-apply=control"`
	Egress  *EgressPolicy `yaml:"egress" jsonschema:"required" jsonschema_extras:"x-sbxr-apply=live"`
}

// Share exposes one physical-host path to a host VM.
type Share struct {
	Path string    `yaml:"path" jsonschema:"required" jsonschema_extras:"x-sbxr-apply=restart"`
	Mode ShareMode `yaml:"mode" jsonschema:"required,enum=ro,enum=rw" jsonschema_extras:"x-sbxr-apply=restart"`
}

// EgressPolicy contains destination rules.
type EgressPolicy struct {
	Allow []EgressRule `yaml:"allow,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
	Deny  []EgressRule `yaml:"deny,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
}

// DNSConfig overrides the physical host's DNS configuration for every host VM.
type DNSConfig struct {
	Upstreams []DNSUpstream `yaml:"upstreams" jsonschema:"required,minItems=1" jsonschema_extras:"x-sbxr-apply=live"`
}

// PortPolicy controls physical-host loopback listeners.
type PortPolicy struct {
	Allow []PortRange `yaml:"allow,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
	Deny  []PortRange `yaml:"deny,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
}

// Credential defines an HTTP credential injection rule without storing a secret.
type Credential struct {
	Name CredentialName `yaml:"name" jsonschema:"required" jsonschema_extras:"x-sbxr-apply=live"`

	Domain string `yaml:"domain" jsonschema:"required,minLength=1,maxLength=254" jsonschema_extras:"x-sbxr-apply=live"`
	Header string `yaml:"header" jsonschema:"required,minLength=1" jsonschema_extras:"x-sbxr-apply=live"`

	//nolint:lll // Go struct tags cannot be concatenated or contain newlines between keys.
	Template string `yaml:"template" jsonschema:"required,minLength=9,maxLength=16392" jsonschema_extras:"x-sbxr-apply=live"`

	Source CredentialSource `yaml:"source" jsonschema:"required" jsonschema_extras:"x-sbxr-apply=live"`
	TTL    *Duration        `yaml:"ttl,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
}

// CredentialSource selects exactly one secret source.
type CredentialSource struct {
	//nolint:lll // Go struct tags cannot be concatenated or contain newlines between keys.
	Keychain *KeychainSource `yaml:"keychain,omitempty" jsonschema:"oneof_required=keychain" jsonschema_extras:"x-sbxr-apply=live"`

	//nolint:lll // Go struct tags cannot be concatenated or contain newlines between keys.
	Command *CommandSource `yaml:"command,omitempty" jsonschema:"oneof_required=command" jsonschema_extras:"x-sbxr-apply=live"`

	File *FileSource `yaml:"file,omitempty" jsonschema:"oneof_required=file" jsonschema_extras:"x-sbxr-apply=live"`
}

// KeychainSource identifies an operating-system keychain item.
type KeychainSource struct {
	Keychain string `yaml:"keychain,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
	Service  string `yaml:"service" jsonschema:"required,minLength=1" jsonschema_extras:"x-sbxr-apply=live"`
	Account  string `yaml:"account" jsonschema:"required,minLength=1" jsonschema_extras:"x-sbxr-apply=live"`
}

// CommandSource runs an argv directly, without a shell.
type CommandSource struct {
	Argv    []string  `yaml:"argv" jsonschema:"required,minItems=1" jsonschema_extras:"x-sbxr-apply=live"`
	Timeout *Duration `yaml:"timeout,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
}

// FileSource reads a secret from a mode-0600 file.
type FileSource struct {
	Path string `yaml:"path" jsonschema:"required,minLength=1" jsonschema_extras:"x-sbxr-apply=live"`
}

// CATrustConfig controls CA injection for newly created containers.
type CATrustConfig struct {
	Inject *bool `yaml:"inject,omitempty" jsonschema_extras:"x-sbxr-apply=live"`
}

// Position identifies a value in a config file.
type Position struct {
	File   string
	Line   int
	Column int
}

// Warning is a non-fatal validation diagnostic.
type Warning struct {
	Position Position
	Message  string
}

// Document retains a typed value and its editable YAML node tree.
type Document[T any] struct {
	Path     string
	Node     *yaml.Node
	Value    T
	Warnings []Warning

	raw       []byte
	locations map[string]Position
	snapshot  *fileSnapshot
}

// Position returns the source position for a slash-separated config path.
func (d *Document[T]) Position(path string) (Position, bool) {
	position, ok := d.locations[path]
	return position, ok
}

// Error is a source-positioned config diagnostic.
type Error struct {
	Position   Position
	Message    string
	Snippet    string
	Suggestion string
}

// Error formats a source-positioned config diagnostic.
func (e *Error) Error() string {
	message := fmt.Sprintf("%s:%d:%d: %s", e.Position.File, e.Position.Line, e.Position.Column, e.Message)
	if e.Suggestion != "" {
		message += "; did you mean " + e.Suggestion + "?"
	}

	if e.Snippet != "" {
		message += "\n  " + e.Snippet
	}

	return message
}
