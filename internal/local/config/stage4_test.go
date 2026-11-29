package config

import (
	"reflect"
	"strings"
	"testing"
)

const (
	stage4Domain              = "example.com"
	stage4AuthorizationHeader = "Authorization"
)

func TestStage4CredentialConfigRoundTrip(t *testing.T) {
	t.Parallel()

	input := []byte(`version: 1
credentials:
  - name: command
    domain: EXAMPLE.COM.
    header: authorization
    template: Bearer {secret}
    source:
      command:
        argv: [/usr/local/bin/read-secret, --account, build]
        timeout: 30s
    ttl: 0s
  - name: file
    domain: xn--bcher-kva.example
    header: X-Api-Key
    template: "{secret}"
    source:
      file:
        path: /Users/example/.config/token
  - name: keychain
    domain: example.com
    header: X-Second-Key
    template: prefix-{secret}-suffix
    source:
      keychain:
        service: dev.sbxr
        account: build
`)

	document, err := ParseHost("hosts/dev.yaml", input)
	if err != nil {
		t.Fatal(err)
	}

	if got := document.Value.Credentials[0].Domain; got != stage4Domain {
		t.Errorf("normalized domain = %q, want example.com", got)
	}

	if got := document.Value.Credentials[0].Header; got != stage4AuthorizationHeader {
		t.Errorf("normalized header = %q, want Authorization", got)
	}

	first, err := FormatHost(document)
	if err != nil {
		t.Fatal(err)
	}

	reparsed, err := ParseHost("hosts/dev.yaml", first)
	if err != nil {
		t.Fatal(err)
	}

	second, err := FormatHost(reparsed)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(document.Value, reparsed.Value) {
		t.Errorf("credential config changed after round trip:\n%#v\n%#v", document.Value, reparsed.Value)
	}

	if string(first) != string(second) {
		t.Errorf("credential config format is not idempotent:\n%s\n%s", first, second)
	}
}

func TestStage4CredentialDomains(t *testing.T) {
	t.Parallel()

	valid := []string{
		stage4Domain,
		"EXAMPLE.COM.",
		"xn--bcher-kva.example",
		"a.b",
		strings.Repeat("a", 63) + ".example",
	}
	for _, domain := range valid {
		if _, err := canonicalCredentialDomain(domain); err != nil {
			t.Errorf("canonicalCredentialDomain(%q): %v", domain, err)
		}
	}

	invalid := []string{
		"",
		"*.example.com",
		"127.0.0.1",
		"[::1]",
		"example.com:443",
		"https://example.com",
		"example..com",
		".example.com",
		"example.com..",
		"-bad.example",
		"bad-.example",
		"bücher.example",
		"xn--.example",
		strings.Repeat("a", 64) + ".example",
		strings.Repeat("a.", 127) + "aa",
	}
	for _, domain := range invalid {
		if canonical, err := canonicalCredentialDomain(domain); err == nil {
			t.Errorf("canonicalCredentialDomain(%q) = %q, want error", domain, canonical)
		}
	}
}

func TestStage4CredentialHeaders(t *testing.T) {
	t.Parallel()

	for _, header := range []string{stage4AuthorizationHeader, "X-Api-Key", "x_custom"} {
		if _, err := canonicalCredentialHeader(header); err != nil {
			t.Errorf("canonicalCredentialHeader(%q): %v", header, err)
		}
	}

	invalid := []string{
		"",
		":authority",
		"bad header",
		"bad\r\nheader",
		"Host",
		"Content-Length",
		"Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Proxy-Connection",
		"TE",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
	}
	for _, header := range invalid {
		if canonical, err := canonicalCredentialHeader(header); err == nil {
			t.Errorf("canonicalCredentialHeader(%q) = %q, want error", header, canonical)
		}
	}
}

func TestStage4CredentialTemplates(t *testing.T) {
	t.Parallel()

	for _, template := range []string{"{secret}", "Bearer {secret}", "prefix-{secret}-suffix"} {
		if err := validateCredentialTemplate(template); err != nil {
			t.Errorf("validateCredentialTemplate(%q): %v", template, err)
		}
	}

	invalid := []string{
		"",
		"Bearer secret",
		"{secret}{secret}",
		"Bearer {secret}\r\nInjected: yes",
		"Bearer\t{secret}",
		strings.Repeat("x", maxCredentialValueBytes) + "{secret}",
	}
	for _, template := range invalid {
		if err := validateCredentialTemplate(template); err == nil {
			t.Errorf("validateCredentialTemplate(%q) succeeded", template)
		}
	}
}

func TestStage4CredentialValidationRejectsAmbiguityAndUnsafeReferences(t *testing.T) {
	t.Parallel()

	base := Credential{
		Name:     "one",
		Domain:   stage4Domain,
		Header:   stage4AuthorizationHeader,
		Template: "Bearer {secret}",
		Source: CredentialSource{
			Keychain: &KeychainSource{Keychain: "", Service: "dev.sbxr", Account: "one"},
		},
	}

	duplicate := base
	duplicate.Name = "two"
	duplicate.Domain = "EXAMPLE.COM."

	duplicate.Header = "authorization"
	if err := validateCredentials([]Credential{base, duplicate}); err == nil {
		t.Fatal("validateCredentials() accepted duplicate canonical domain/header")
	}

	cases := map[string]Credential{
		"relative command": credentialWithCommand(base, []string{"read-secret"}, "5s"),
		"long command":     credentialWithCommand(base, []string{"/usr/bin/read-secret"}, "31s"),
		"relative file":    credentialWithFile(base, "token"),
		"empty keychain":   credentialWithKeychain(base, "", "account"),
		"multiple sources": credentialWithMultipleSources(base),
	}
	for name, credential := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if err := validateCredentials([]Credential{credential}); err == nil {
				t.Fatal("validateCredentials() succeeded")
			}
		})
	}
}

func TestStage4CredentialErrorsRedactTokenLikeValues(t *testing.T) {
	t.Parallel()

	const canary = "ghp_DO_NOT_PRINT_THIS_CANARY"

	input := []byte(`version: 1
credentials:
  - name: api
    domain: example.com
    header: Authorization
    template: Bearer ` + canary + ` {secret}
    source:
      file:
        path: /Users/example/token
`)

	_, err := ParseHost("hosts/dev.yaml", input)
	if err == nil {
		t.Fatal("ParseHost() accepted a token-like config value")
	}

	if strings.Contains(err.Error(), canary) {
		t.Errorf("config error exposed token-like value: %q", err)
	}

	if !strings.Contains(err.Error(), "<redacted>") {
		t.Errorf("config error lacks redacted snippet: %q", err)
	}
}

func TestStage4CredentialValidationDoesNotEchoFields(t *testing.T) {
	t.Parallel()

	const canary = "private-canary..example"

	input := []byte(`version: 1
credentials:
  - name: api
    domain: ` + canary + `
    header: Authorization
    template: Bearer {secret}
    source:
      file:
        path: /Users/example/token
`)

	_, err := ParseHost("hosts/dev.yaml", input)
	if err == nil {
		t.Fatal("ParseHost() accepted an invalid credential domain")
	}

	if strings.Contains(err.Error(), canary) {
		t.Errorf("config error exposed credential field: %q", err)
	}
}

func TestContainsTokenLikeUsesAValueBoundary(t *testing.T) {
	t.Parallel()

	if containsTokenLike([]byte("disk-cache")) {
		t.Error("ordinary hyphenated value was classified as a token")
	}

	if !containsTokenLike([]byte("Bearer ghp_example")) {
		t.Error("embedded token prefix was not classified as a token")
	}
}

func credentialWithCommand(base Credential, argv []string, timeout Duration) Credential {
	base.Source = CredentialSource{Command: &CommandSource{Argv: argv, Timeout: &timeout}}
	return base
}

func credentialWithFile(base Credential, path string) Credential {
	base.Source = CredentialSource{File: &FileSource{Path: path}}
	return base
}

func credentialWithKeychain(base Credential, service, account string) Credential {
	base.Source = CredentialSource{
		Keychain: &KeychainSource{Keychain: "", Service: service, Account: account},
	}

	return base
}

func credentialWithMultipleSources(base Credential) Credential {
	base.Source.File = &FileSource{Path: "/Users/example/token"}
	return base
}
