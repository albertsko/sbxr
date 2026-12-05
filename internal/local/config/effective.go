package config

import (
	"errors"
	"fmt"
	"slices"
)

const (
	defaultCPUs          CPUCount  = 2
	defaultMemory        ByteSize  = "2GiB"
	defaultDiskCap       ByteSize  = "64GiB"
	defaultIdleTimeout   Duration  = "15m"
	defaultCredentialTTL Duration  = "5m"
	defaultPortRange     PortRange = "1024-65535"
)

// SourceKind identifies where an effective value came from.
type SourceKind string

const (
	SourceDefault SourceKind = "default" // SourceDefault marks an sbxr built-in default.
	SourceFile    SourceKind = "file"    // SourceFile marks a value from a config file.
	SourcePreset  SourceKind = "preset"  // SourcePreset marks a value from an egress preset.
)

// Source identifies the origin of an effective value.
type Source struct {
	Kind   SourceKind
	File   string
	Line   int
	Preset PresetName
}

// Attributed holds a typed value and its origin.
type Attributed[T any] struct {
	Value  T
	Source Source
}

// EffectiveEgress is a source-attributed egress policy.
type EffectiveEgress struct {
	Allow []Attributed[EgressRule]
	Deny  []Attributed[EgressRule]
}

// EffectivePorts is a source-attributed physical-host port policy.
type EffectivePorts struct {
	Allow Attributed[[]PortRange]
	Deny  Attributed[[]PortRange]
}

// EffectiveHost is the fully merged, typed host VM configuration.
type EffectiveHost struct {
	CPUs            Attributed[CPUCount]
	Memory          Attributed[ByteSize]
	Disk            Attributed[ByteSize]
	IdleTimeout     Attributed[Duration]
	Shares          Attributed[[]Share]
	RegistryMirrors Attributed[[]string]
	Presets         Attributed[[]PresetName]
	Egress          EffectiveEgress
	Ports           EffectivePorts
	Credentials     Attributed[[]Credential]
	CAKeyStore      Attributed[CAKeyStore]
	CATrustInject   Attributed[bool]
}

// ResolveEffective merges built-in defaults, global defaults, a host file, and its presets.
func ResolveEffective(
	global *Document[GlobalConfig],
	host *Document[HostConfig],
	presets map[PresetName]*Document[PresetConfig],
) (EffectiveHost, error) {
	if global == nil || host == nil {
		return EffectiveHost{}, errors.New("global and host documents are required")
	}

	if err := ValidateGlobal(&global.Value); err != nil {
		return EffectiveHost{}, fmt.Errorf("validate global config: %w", err)
	}

	if err := ValidateHost(&host.Value); err != nil {
		return EffectiveHost{}, fmt.Errorf("validate host config: %w", err)
	}

	effective := defaultEffective()
	applyGlobalDefaults(&effective, global)
	applyHost(&effective, host)

	for _, name := range host.Value.Presets {
		preset, ok := presets[name]
		if !ok {
			return EffectiveHost{}, fmt.Errorf("preset %q is not loaded", name)
		}

		if err := ValidatePreset(&preset.Value); err != nil {
			return EffectiveHost{}, fmt.Errorf("validate preset %q: %w", name, err)
		}

		applyPreset(&effective, name, preset)
	}

	return effective, nil
}

func defaultEffective() EffectiveHost {
	return EffectiveHost{
		CPUs:            attributedDefault(defaultCPUs),
		Memory:          attributedDefault(defaultMemory),
		Disk:            attributedDefault(defaultDiskCap),
		IdleTimeout:     attributedDefault(defaultIdleTimeout),
		Shares:          attributedDefault([]Share(nil)),
		RegistryMirrors: attributedDefault([]string(nil)),
		Presets:         attributedDefault([]PresetName(nil)),
		Egress:          EffectiveEgress{},
		Ports: EffectivePorts{
			Allow: attributedDefault([]PortRange{defaultPortRange}),
			Deny:  attributedDefault([]PortRange(nil)),
		},
		Credentials:   attributedDefault([]Credential(nil)),
		CAKeyStore:    attributedDefault(CAKeyStoreFile),
		CATrustInject: attributedDefault(true),
	}
}

func attributedDefault[T any](value T) Attributed[T] {
	return Attributed[T]{
		Value: value,
		Source: Source{
			Kind:   SourceDefault,
			File:   "",
			Line:   0,
			Preset: "",
		},
	}
}

func applyGlobalDefaults(effective *EffectiveHost, doc *Document[GlobalConfig]) {
	defaults := doc.Value.Defaults
	if defaults == nil {
		return
	}

	if defaults.CPUs != nil {
		effective.CPUs = Attributed[CPUCount]{Value: *defaults.CPUs, Source: fileSource(doc, "/defaults/cpus")}
	}

	if defaults.Memory != nil {
		effective.Memory = Attributed[ByteSize]{Value: *defaults.Memory, Source: fileSource(doc, "/defaults/memory")}
	}

	if defaults.DiskCap != nil {
		effective.Disk = Attributed[ByteSize]{Value: *defaults.DiskCap, Source: fileSource(doc, "/defaults/disk_cap")}
	}

	if defaults.IdleTimeout != nil {
		effective.IdleTimeout = Attributed[Duration]{
			Value:  *defaults.IdleTimeout,
			Source: fileSource(doc, "/defaults/idle_timeout"),
		}
	}

	if defaults.RegistryMirrors != nil {
		effective.RegistryMirrors = Attributed[[]string]{
			Value:  slices.Clone(defaults.RegistryMirrors),
			Source: fileSource(doc, "/defaults/registry_mirrors"),
		}
	}

	if defaults.CATrust != nil && defaults.CATrust.Inject != nil {
		effective.CATrustInject = Attributed[bool]{
			Value:  *defaults.CATrust.Inject,
			Source: fileSource(doc, "/defaults/ca_trust/inject"),
		}
	}
}

func applyHost(effective *EffectiveHost, doc *Document[HostConfig]) {
	host := &doc.Value

	if host.CPUs != nil {
		effective.CPUs = Attributed[CPUCount]{Value: *host.CPUs, Source: fileSource(doc, "/cpus")}
	}

	if host.Memory != nil {
		effective.Memory = Attributed[ByteSize]{Value: *host.Memory, Source: fileSource(doc, "/memory")}
	}

	if host.Disk != nil {
		effective.Disk = Attributed[ByteSize]{Value: *host.Disk, Source: fileSource(doc, "/disk")}
	}

	if host.IdleTimeout != nil {
		effective.IdleTimeout = Attributed[Duration]{Value: *host.IdleTimeout, Source: fileSource(doc, "/idle_timeout")}
	}

	if host.Shares != nil {
		effective.Shares = Attributed[[]Share]{Value: slices.Clone(host.Shares), Source: fileSource(doc, "/shares")}
	}

	if host.RegistryMirrors != nil {
		effective.RegistryMirrors = Attributed[[]string]{
			Value:  slices.Clone(host.RegistryMirrors),
			Source: fileSource(doc, "/registry_mirrors"),
		}
	}

	if host.Presets != nil {
		effective.Presets = Attributed[[]PresetName]{
			Value:  slices.Clone(host.Presets),
			Source: fileSource(doc, "/presets"),
		}
	}

	if host.Egress != nil {
		appendRules(&effective.Egress.Allow, host.Egress.Allow, fileSource(doc, "/egress/allow"))
		appendRules(&effective.Egress.Deny, host.Egress.Deny, fileSource(doc, "/egress/deny"))
	}

	if host.Ports != nil {
		if host.Ports.Allow != nil {
			effective.Ports.Allow = Attributed[[]PortRange]{
				Value:  slices.Clone(host.Ports.Allow),
				Source: fileSource(doc, "/ports/allow"),
			}
		}

		if host.Ports.Deny != nil {
			effective.Ports.Deny = Attributed[[]PortRange]{
				Value:  slices.Clone(host.Ports.Deny),
				Source: fileSource(doc, "/ports/deny"),
			}
		}
	}

	if host.Credentials != nil {
		effective.Credentials = Attributed[[]Credential]{
			Value:  effectiveCredentials(host.Credentials),
			Source: fileSource(doc, "/credentials"),
		}
	}

	if host.CAKeyStore != nil {
		effective.CAKeyStore = Attributed[CAKeyStore]{Value: *host.CAKeyStore, Source: fileSource(doc, "/ca_key_store")}
	}

	if host.CATrust != nil && host.CATrust.Inject != nil {
		effective.CATrustInject = Attributed[bool]{
			Value:  *host.CATrust.Inject,
			Source: fileSource(doc, "/ca_trust/inject"),
		}
	}
}

func effectiveCredentials(credentials []Credential) []Credential {
	effective := slices.Clone(credentials)

	for index := range effective {
		effective[index].Source.Keychain = cloneKeychainSource(effective[index].Source.Keychain)
		effective[index].Source.Command = cloneCommandSource(effective[index].Source.Command)

		effective[index].Source.File = cloneFileSource(effective[index].Source.File)
		if effective[index].TTL == nil {
			ttl := defaultCredentialTTL
			effective[index].TTL = &ttl
		} else {
			ttl := *effective[index].TTL
			effective[index].TTL = &ttl
		}
	}

	return effective
}

func cloneKeychainSource(source *KeychainSource) *KeychainSource {
	if source == nil {
		return nil
	}

	cloned := *source

	return &cloned
}

func cloneCommandSource(source *CommandSource) *CommandSource {
	if source == nil {
		return nil
	}

	cloned := *source
	cloned.Argv = slices.Clone(source.Argv)

	return &cloned
}

func cloneFileSource(source *FileSource) *FileSource {
	if source == nil {
		return nil
	}

	cloned := *source

	return &cloned
}

func applyPreset(effective *EffectiveHost, name PresetName, doc *Document[PresetConfig]) {
	source := Source{Kind: SourcePreset, File: doc.Path, Line: 0, Preset: name}
	if position, ok := doc.Position("/egress/allow"); ok {
		source.Line = position.Line
	}

	appendRules(&effective.Egress.Allow, doc.Value.Egress.Allow, source)

	source = Source{Kind: SourcePreset, File: doc.Path, Line: 0, Preset: name}
	if position, ok := doc.Position("/egress/deny"); ok {
		source.Line = position.Line
	}

	appendRules(&effective.Egress.Deny, doc.Value.Egress.Deny, source)
}

func appendRules(destination *[]Attributed[EgressRule], rules []EgressRule, source Source) {
	seen := make(map[EgressRule]struct{}, len(*destination)+len(rules))
	for _, rule := range *destination {
		seen[rule.Value] = struct{}{}
	}

	for _, rule := range rules {
		if _, ok := seen[rule]; ok {
			continue
		}

		*destination = append(*destination, Attributed[EgressRule]{Value: rule, Source: source})
		seen[rule] = struct{}{}
	}
}

func fileSource[T any](doc *Document[T], path string) Source {
	source := Source{Kind: SourceFile, File: doc.Path, Line: 0, Preset: ""}
	if position, ok := doc.Position(path); ok {
		source.Line = position.Line
	}

	return source
}
