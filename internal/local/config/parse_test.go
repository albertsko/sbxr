package config

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestValidateRegistryMirrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mirror  string
		wantErr bool
	}{
		{name: "HTTPS domain", mirror: "https://mirror.example.com"},
		{name: "HTTP IPv4", mirror: "http://192.0.2.10:5000"},
		{name: "HTTP IPv6", mirror: "http://[2001:db8::10]:5000"},
		{name: "HTTP domain", mirror: "http://mirror.example.com:5000", wantErr: true},
		{name: "HTTP loopback", mirror: "http://127.0.0.1:5000", wantErr: true},
		{name: "HTTP IPv6 loopback", mirror: "http://[::1]:5000", wantErr: true},
		{name: "HTTP unspecified", mirror: "http://0.0.0.0:5000", wantErr: true},
		{name: "HTTP missing port", mirror: "http://192.0.2.10", wantErr: true},
		{name: "HTTP zero port", mirror: "http://192.0.2.10:0", wantErr: true},
		{name: "HTTP oversized port", mirror: "http://192.0.2.10:65536", wantErr: true},
		{name: "HTTPS credentials", mirror: "https://user@mirror.example.com", wantErr: true},
		{name: "unsupported scheme", mirror: "ftp://192.0.2.10:5000", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := validateRegistryMirrors([]string{test.mirror})
			if got := err != nil; got != test.wantErr {
				t.Fatalf("validateRegistryMirrors(%q) error = %v, wantErr %t", test.mirror, err, test.wantErr)
			}
		})
	}
}

const validHostYAML = `version: 1
cpus: 4
memory: 4GiB
disk: 100GiB
idle_timeout: 20m
shares:
  - path: ~/work
    mode: ro
registry_mirrors:
  - https://mirror.example.com
presets:
  - npm
egress:
  allow:
    - example.com
  deny:
    - 192.0.2.0/24
ports:
  allow:
    - 1024-65535
  deny:
    - 4000
credentials:
  - name: github
    domain: api.github.com
    header: Authorization
    template: Bearer {secret}
    source:
      command:
        argv:
          - /usr/bin/security
          - find-generic-password
        timeout: 3s
    ttl: 5m
ca_key_store: keychain
ca_trust:
  inject: true
`

const cpuPath = "/cpus"

func TestParseHost(t *testing.T) {
	t.Parallel()

	document, err := ParseHost("hosts/dev.yaml", []byte(validHostYAML))
	if err != nil {
		t.Fatal(err)
	}

	if got := *document.Value.CPUs; got != 4 {
		t.Errorf("cpus = %d, want 4", got)
	}

	if got := document.Value.Credentials[0].Name; got != "github" {
		t.Errorf("credential name = %q, want github", got)
	}

	if position, ok := document.Position("/credentials"); !ok || position.Line != 24 {
		t.Errorf("credentials position = %#v, %t, want line 24", position, ok)
	}
}

func TestParseRejectsForbiddenYAML(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "unknown key", input: "version: 1\ncpuz: 2\n", want: `unknown key "cpuz"; did you mean "cpus"?`},
		{name: "duplicate key", input: "version: 1\ncpus: 1\ncpus: 2\n", want: `duplicate key "cpus"`},
		{name: "anchor", input: "version: 1\ncpus: &count 2\n", want: "YAML anchors are not allowed"},
		{name: "custom tag", input: "version: 1\ncpus: !count 2\n", want: "custom YAML tag"},
		{name: "null", input: "version: 1\ncpus: null\n", want: "null values are not allowed"},
		{name: "multiple documents", input: "version: 1\n---\nversion: 1\n", want: "multiple"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := ParseHost("hosts/dev.yaml", []byte(tt.input))
			if err == nil {
				t.Fatal("ParseHost() succeeded, want error")
			}

			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want text %q", err, tt.want)
			}

			if !strings.Contains(err.Error(), "hosts/dev.yaml:") {
				t.Errorf("error = %q, want file position", err)
			}
		})
	}
}

func TestParseRejectsTokenLookingValue(t *testing.T) {
	t.Parallel()

	input := strings.Replace(validHostYAML, "find-generic-password", "ghp_not-a-real-token", 1)

	_, err := ParseHost("hosts/dev.yaml", []byte(input))
	if err == nil {
		t.Fatal("ParseHost() succeeded, want error")
	}

	if !strings.Contains(err.Error(), "sbxr cred add") {
		t.Errorf("error = %q, want credential-storage hint", err)
	}
}

func TestParseWarnsAboutYAML11Ambiguity(t *testing.T) {
	t.Parallel()

	for _, ambiguous := range []string{"no", "on", "1.10"} {
		input := `version: 1
credentials:
  - name: test
    domain: example.com
    header: Authorization
    template: Bearer {secret}
    source:
      keychain:
        service: sbxr
        account: ` + ambiguous + `
`

		document, err := ParseHost("hosts/ambiguous.yaml", []byte(input))
		if err != nil {
			t.Errorf("ParseHost() with %q: %v", ambiguous, err)
			continue
		}

		if len(document.Warnings) != 1 {
			t.Errorf("warnings for %q = %#v, want one", ambiguous, document.Warnings)
			continue
		}

		if document.Warnings[0].Position.Line != 10 {
			t.Errorf("warning line for %q = %d, want 10", ambiguous, document.Warnings[0].Position.Line)
		}
	}
}

const testBearerTemplate = "Bearer {secret}"

func TestParseWarnsAboutBracedSecretTemplate(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		template string
		warn     bool
	}{
		{template: `"Bearer {{secret}}"`, warn: true},
		{template: `"Bearer {{secret}"`, warn: true},
		{template: `"Bearer {secret}}"`, warn: true},
		{template: testBearerTemplate, warn: false},
		{template: `'{"token":"{secret}"}'`, warn: false},
	} {
		input := `version: 1
credentials:
  - name: test
    domain: example.com
    header: Authorization
    template: ` + test.template + `
    source:
      file:
        path: /Users/example/token
`

		document, err := ParseHost("hosts/braced.yaml", []byte(input))
		if err != nil {
			t.Errorf("ParseHost() with template %s: %v", test.template, err)
			continue
		}

		if got := len(document.Warnings) == 1; got != test.warn {
			t.Errorf("warnings for template %s = %#v, want warning %t", test.template, document.Warnings, test.warn)
			continue
		}

		if test.warn && (document.Warnings[0].Position.Line != 6 ||
			!strings.Contains(document.Warnings[0].Message, "template uses {{secret}}; write {secret} instead")) {
			t.Errorf("warning for template %s = %#v", test.template, document.Warnings[0])
		}
	}
}

func TestParseIgnoresBracedSecretOutsideTemplates(t *testing.T) {
	t.Parallel()

	// Only credential templates render {secret}; other values may contain the text literally.
	document, err := ParseHost("hosts/literal.yaml", []byte(`version: 1
credentials:
  - name: test
    domain: example.com
    header: Authorization
    template: Bearer {secret}
    source:
      command:
        argv: [/usr/local/bin/read-secret, "{{secret}}"]
`))
	if err != nil {
		t.Fatal(err)
	}

	if len(document.Warnings) != 0 {
		t.Fatalf("warnings = %#v, want none", document.Warnings)
	}
}

func TestCredentialShape(t *testing.T) {
	t.Parallel()

	for template, want := range map[string]string{
		testBearerTemplate:  "Bearer <secret>",
		"Bearer {{secret}}": "Bearer {<secret>}",
		"token={secret};":   "token=<secret>;",
	} {
		if got := CredentialShape(template); got != want {
			t.Errorf("CredentialShape(%q) = %q, want %q", template, got, want)
		}
	}
}

func TestParseRejectsFutureVersion(t *testing.T) {
	t.Parallel()

	_, err := ParseGlobal("config.yaml", []byte("version: 2\n"))
	if err == nil {
		t.Fatal("ParseGlobal() succeeded, want error")
	}

	if !strings.Contains(err.Error(), "version 2") || !strings.Contains(err.Error(), "version 1") {
		t.Errorf("error = %q, want current and supported versions", err)
	}
}

func TestIsConfigError(t *testing.T) {
	t.Parallel()

	_, err := ParseHost("hosts/dev.yaml", []byte("version: 1\nunknown: true\n"))
	if !IsConfigError(err) {
		t.Fatalf("IsConfigError(%v) = false, want true", err)
	}

	var configErr *Error
	if !errors.As(err, &configErr) {
		t.Fatal("error does not contain *ConfigError")
	}

	if configErr.Snippet != "unknown: true" {
		t.Errorf("snippet = %q, want unknown line", configErr.Snippet)
	}
}

func FuzzParseFormatHost(f *testing.F) {
	f.Add([]byte(validHostYAML))
	f.Add([]byte("version: 1\n"))
	f.Add([]byte("version: 1\npresets: [pypi, npm]\n"))

	f.Fuzz(func(t *testing.T, input []byte) {
		document, err := ParseHost("fuzz.yaml", input)
		if err != nil {
			return
		}

		formatted, err := FormatHost(document)
		if err != nil {
			t.Fatal(err)
		}

		reparsed, err := ParseHost("fuzz.yaml", formatted)
		if err != nil {
			t.Fatal(err)
		}

		if !reflect.DeepEqual(document.Value, reparsed.Value) {
			t.Fatalf("typed value changed after format: %#v != %#v", document.Value, reparsed.Value)
		}

		second, err := FormatHost(reparsed)
		if err != nil {
			t.Fatal(err)
		}

		if string(formatted) != string(second) {
			t.Fatalf("format is not idempotent:\nfirst:\n%s\nsecond:\n%s", formatted, second)
		}
	})
}
