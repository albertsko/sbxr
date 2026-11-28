package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestFormatHostIsCanonicalAndIdempotent(t *testing.T) {
	t.Parallel()

	input := `memory: 4GiB
# keep cpu comment
cpus: 2 # keep inline
version: 1
presets: [pypi, npm]
shares: [{mode: rw, path: /z}, {path: /a, mode: ro}]
egress: {deny: [z.example, a.example], allow: [b.example, a.example]}
`

	document, err := ParseHost("hosts/dev.yaml", []byte(input))
	if err != nil {
		t.Fatal(err)
	}

	first, err := FormatHost(document)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(string(first), "# yaml-language-server: $schema=https://schemas.sbxr.dev/v1/host.json\n") {
		t.Errorf("formatted config lacks modeline:\n%s", first)
	}

	if !strings.Contains(string(first), "# keep cpu comment") || !strings.Contains(string(first), "# keep inline") {
		t.Errorf("formatted config lost comments:\n%s", first)
	}

	if strings.Contains(string(first), "[pypi, npm]") || strings.Contains(string(first), "{deny:") {
		t.Errorf("formatted config kept flow style:\n%s", first)
	}

	if strings.Index(string(first), "version:") > strings.Index(string(first), "cpus:") {
		t.Errorf("formatted keys are not in schema order:\n%s", first)
	}

	if strings.Index(string(first), "- npm") > strings.Index(string(first), "- pypi") {
		t.Errorf("presets are not sorted:\n%s", first)
	}

	if strings.Index(string(first), "path: /a") > strings.Index(string(first), "path: /z") {
		t.Errorf("shares are not sorted by path:\n%s", first)
	}

	reparsed, err := ParseHost("hosts/dev.yaml", first)
	if err != nil {
		t.Fatal(err)
	}

	second, err := FormatHost(reparsed)
	if err != nil {
		t.Fatal(err)
	}

	if string(first) != string(second) {
		t.Errorf("format is not idempotent:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}

func TestEditHostKeepsComments(t *testing.T) {
	t.Parallel()

	input := "version: 1\n# CPU choice\ncpus: 2 # tuned\n"

	document, err := ParseHost("hosts/dev.yaml", []byte(input))
	if err != nil {
		t.Fatal(err)
	}

	edited, err := EditHost(document, Edit{Path: cpuPath, Value: 4})
	if err != nil {
		t.Fatal(err)
	}

	formatted, err := FormatHost(edited)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(formatted), "# CPU choice") || !strings.Contains(string(formatted), "# tuned") {
		t.Errorf("edit lost comments:\n%s", formatted)
	}

	if got := *edited.Value.CPUs; got != 4 {
		t.Errorf("cpus = %d, want 4", got)
	}
}

func TestEditHostRollsBackInvalidEdit(t *testing.T) {
	t.Parallel()

	document, err := ParseHost("hosts/dev.yaml", []byte("version: 1\ncpus: 2\n"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := EditHost(document, Edit{Path: cpuPath, Value: 0}); err == nil {
		t.Fatal("EditHost() succeeded, want validation error")
	}

	formatted, err := FormatHost(document)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(formatted), "cpus: 2") {
		t.Errorf("failed edit changed original:\n%s", formatted)
	}
}

func TestFormatRoundTripPreservesTypedValue(t *testing.T) {
	t.Parallel()

	document, err := ParseHost("hosts/dev.yaml", []byte(validHostYAML))
	if err != nil {
		t.Fatal(err)
	}

	formatted, err := FormatHost(document)
	if err != nil {
		t.Fatal(err)
	}

	reparsed, err := ParseHost("hosts/dev.yaml", formatted)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(document.Value, reparsed.Value) {
		t.Errorf("typed value changed:\n%#v\n%#v", document.Value, reparsed.Value)
	}
}

func TestUnifiedDiff(t *testing.T) {
	t.Parallel()

	diff := UnifiedDiff("config.yaml", []byte("version: 1\n"), []byte("version: 1\ndefault_host: dev\n"))
	for _, text := range []string{"--- config.yaml", "+++ config.yaml", "-version: 1", "+default_host: dev"} {
		if !strings.Contains(diff, text) {
			t.Errorf("diff %q lacks %q", diff, text)
		}
	}
}
