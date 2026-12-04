package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

const registriesPresetName PresetName = "registries"

func TestGlobalDNSRoundTripAndFormatIdempotence(t *testing.T) {
	t.Parallel()

	input := []byte(`dns: {upstreams: ["[2001:db8::53]:5353", "192.0.2.53:53"]}
version: 1
`)

	document, err := ParseGlobal("config.yaml", input)
	if err != nil {
		t.Fatal(err)
	}

	first, err := FormatGlobal(document)
	if err != nil {
		t.Fatal(err)
	}

	reparsed, err := ParseGlobal("config.yaml", first)
	if err != nil {
		t.Fatal(err)
	}

	second, err := FormatGlobal(reparsed)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(document.Value, reparsed.Value) {
		t.Errorf("round trip = %#v, want %#v", reparsed.Value, document.Value)
	}

	if string(first) != string(second) {
		t.Errorf("format is not idempotent:\nfirst:\n%s\nsecond:\n%s", first, second)
	}

	if !strings.Contains(string(first), "dns:\n  upstreams:") {
		t.Errorf("formatted global config lacks dns.upstreams:\n%s", first)
	}
}

func TestDNSUpstreamsAreGlobalOnlyIPPortEndpoints(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"empty":          "version: 1\ndns:\n  upstreams: []\n",
		"hostname":       "version: 1\ndns:\n  upstreams: [dns.example:53]\n",
		"missing port":   "version: 1\ndns:\n  upstreams: [192.0.2.53]\n",
		"zero port":      "version: 1\ndns:\n  upstreams: [192.0.2.53:0]\n",
		"zone":           "version: 1\ndns:\n  upstreams: ['[fe80::1%en0]:53']\n",
		"duplicate":      "version: 1\ndns:\n  upstreams: [192.0.2.53:53, 192.0.2.53:53]\n",
		"under defaults": "version: 1\ndefaults:\n  dns:\n    upstreams: [192.0.2.53:53]\n",
	}

	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := ParseGlobal("config.yaml", []byte(input)); err == nil {
				t.Fatal("ParseGlobal() succeeded, want dns.upstreams error")
			}
		})
	}

	if _, err := ParseHost(
		"hosts/dev.yaml",
		[]byte("version: 1\ndns:\n  upstreams: [192.0.2.53:53]\n"),
	); err == nil {
		t.Fatal("ParseHost() accepted dns.upstreams")
	}
}

func TestNewHostConfigIncludesRegistriesPreset(t *testing.T) {
	t.Parallel()

	config := NewHostConfig()
	if !reflect.DeepEqual(config.Presets, []PresetName{registriesPresetName}) {
		t.Errorf("new host presets = %v, want [registries]", config.Presets)
	}

	document, err := NewHostDocument("hosts/dev.yaml", config)
	if err != nil {
		t.Fatal(err)
	}

	formatted, err := FormatHost(document)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(formatted), "presets:\n- registries") {
		t.Errorf("new host file lacks registries preset:\n%s", formatted)
	}
}

func TestBuiltinPresetNamesAndRules(t *testing.T) {
	t.Parallel()

	wantNames := []PresetName{"goproxy", "npm", "pypi", registriesPresetName}
	if got := BuiltinPresetNames(); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("built-in preset names = %v, want %v", got, wantNames)
	}

	cases := map[PresetName][]EgressRule{
		"goproxy": {"proxy.golang.org", "sum.golang.org"},
		"npm":     {"registry.npmjs.org"},
		"pypi":    {"files.pythonhosted.org", "pypi.org"},
		registriesPresetName: {
			"*.data.mcr.microsoft.com",
			"auth.docker.io",
			"cdn01.quay.io",
			"d2glxqk2uabbnd.cloudfront.net",
			"gcr.io",
			"ghcr.io",
			"mcr.microsoft.com",
			"pkg-containers.githubusercontent.com",
			"production.cloudfront.docker.com",
			"public.ecr.aws",
			"quay.io",
			"registry-1.docker.io",
			"us-docker.pkg.dev",
		},
	}

	for name, rules := range cases {
		document, err := BuiltinPreset(name)
		if err != nil {
			t.Fatalf("BuiltinPreset(%q): %v", name, err)
		}

		for _, rule := range rules {
			if !slices.Contains(document.Value.Egress.Allow, rule) {
				t.Errorf("BuiltinPreset(%q) lacks %q", name, rule)
			}
		}
	}
}
