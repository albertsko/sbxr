package config

import (
	"reflect"
	"testing"
)

const npmPreset PresetName = "npm"

func TestResolveEffectiveTracksSources(t *testing.T) {
	t.Parallel()

	global, err := ParseGlobal("config.yaml", []byte(`version: 1
defaults:
  cpus: 3
  memory: 3GiB
  ca_trust:
    inject: false
`))
	if err != nil {
		t.Fatal(err)
	}

	host, err := ParseHost("hosts/dev.yaml", []byte(`version: 1
memory: 4GiB
presets:
  - npm
egress:
  allow:
    - host.example
`))
	if err != nil {
		t.Fatal(err)
	}

	npm, err := BuiltinPreset(npmPreset)
	if err != nil {
		t.Fatal(err)
	}

	effective, err := ResolveEffective(global, host, map[PresetName]*Document[PresetConfig]{npmPreset: npm})
	if err != nil {
		t.Fatal(err)
	}

	if effective.CPUs.Value != 3 || effective.CPUs.Source.File != "config.yaml" || effective.CPUs.Source.Line != 3 {
		t.Errorf("cpus = %#v, want config.yaml line 3", effective.CPUs)
	}

	if effective.Memory.Value != "4GiB" || effective.Memory.Source.File != "hosts/dev.yaml" ||
		effective.Memory.Source.Line != 2 {
		t.Errorf("memory = %#v, want host line 2", effective.Memory)
	}

	if effective.Disk.Value != defaultDiskCap || effective.Disk.Source.Kind != SourceDefault {
		t.Errorf("disk = %#v, want built-in default", effective.Disk)
	}

	if len(effective.Egress.Allow) != 2 {
		t.Fatalf("allow rules = %#v, want host and preset", effective.Egress.Allow)
	}

	if effective.Egress.Allow[0].Source.Kind != SourceFile {
		t.Errorf("host rule source = %#v, want file", effective.Egress.Allow[0].Source)
	}

	if effective.Egress.Allow[1].Source.Kind != SourcePreset || effective.Egress.Allow[1].Source.Preset != npmPreset {
		t.Errorf("preset rule source = %#v, want npm preset", effective.Egress.Allow[1].Source)
	}

	if effective.CATrustInject.Value {
		t.Error("ca_trust.inject = true, want false from defaults")
	}
}

func TestBuiltinPresets(t *testing.T) {
	t.Parallel()

	for _, name := range BuiltinPresetNames() {
		document, err := BuiltinPreset(name)
		if err != nil {
			t.Errorf("BuiltinPreset(%q): %v", name, err)
			continue
		}

		if len(document.Value.Egress.Allow) == 0 {
			t.Errorf("BuiltinPreset(%q) has no allow rules", name)
		}
	}
}

func TestResolveEffectiveRollsBackMissingPreset(t *testing.T) {
	t.Parallel()

	global, err := ParseGlobal("config.yaml", []byte("version: 1\n"))
	if err != nil {
		t.Fatal(err)
	}

	host, err := ParseHost("hosts/dev.yaml", []byte("version: 1\npresets: [npm, missing]\n"))
	if err != nil {
		t.Fatal(err)
	}

	npm, err := BuiltinPreset(npmPreset)
	if err != nil {
		t.Fatal(err)
	}

	effective, err := ResolveEffective(global, host, map[PresetName]*Document[PresetConfig]{npmPreset: npm})
	if err == nil {
		t.Fatal("ResolveEffective() succeeded, want missing-preset error")
	}

	if !reflect.DeepEqual(effective, EffectiveHost{}) {
		t.Errorf("effective config = %#v, want zero value on rollback", effective)
	}
}

func TestResolveEffectiveAppliesNestedDefaults(t *testing.T) {
	t.Parallel()

	global, err := ParseGlobal("config.yaml", []byte("version: 1\n"))
	if err != nil {
		t.Fatal(err)
	}

	host, err := ParseHost("hosts/dev.yaml", []byte(`version: 1
ports:
  deny:
    - 4000
credentials:
  - name: example
    domain: example.com
    header: Authorization
    template: Bearer {secret}
    source:
      keychain:
        service: sbxr
        account: example
`))
	if err != nil {
		t.Fatal(err)
	}

	effective, err := ResolveEffective(global, host, map[PresetName]*Document[PresetConfig]{})
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(effective.Ports.Allow.Value, []PortRange{defaultPortRange}) ||
		effective.Ports.Allow.Source.Kind != SourceDefault {
		t.Errorf("ports.allow = %#v, want default range", effective.Ports.Allow)
	}

	if !reflect.DeepEqual(effective.Ports.Deny.Value, []PortRange{"4000"}) ||
		effective.Ports.Deny.Source.Kind != SourceFile {
		t.Errorf("ports.deny = %#v, want host file rule", effective.Ports.Deny)
	}

	if got := *effective.Credentials.Value[0].TTL; got != defaultCredentialTTL {
		t.Errorf("credential ttl = %q, want %q", got, defaultCredentialTTL)
	}
}
