package vm_test

import (
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/vm"
)

const (
	credentialHost = "api.github.com"
	credentialIP   = "127.0.0.1"
)

func TestCredentialRules(t *testing.T) {
	t.Parallel()

	rule := vm.Credential{Host: credentialHost, Secret: "github-token"}
	got, err := rule.Normalized()

	want := vm.Credential{
		Host:     credentialHost,
		Header:   "Authorization",
		Template: "Bearer {secret}",
		Secret:   "github-token",
	}
	if err != nil || got != want {
		t.Errorf("normalized = %+v, %v; want %+v", got, err, want)
	}

	for _, host := range []string{
		"API.github.com",
		"api.github.com.",
		"*.github.com",
		credentialIP,
		"::1",
		"a:443",
		"a..b",
		"",
		"bücher.example",
		"-a.test",
		"a-.test",
		"a_b.test",
		"xn--.test",
		"xn--a.test",
		strings.Repeat("a",
			64) + ".test",
		strings.Repeat("a.",
			127) + "a",
	} {
		rule.Host = host
		if _, err := rule.Normalized(); err == nil {
			t.Errorf("accepted host %q", host)
		}
	}

	for _, host := range []string{credentialHost, "xn--bcher-kva.example", "a", "a-b.test"} {
		rule.Host = host
		if _, err := rule.Normalized(); err != nil {
			t.Errorf("host %q: %v", host, err)
		}
	}

	rule = want

	for _, header := range []string{
		"Host",
		"Connection",
		"Content-Length",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Proxy-Connection",
		"Proxy-Custom",
		"TE",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
		"Bad\r\nX",
		"bad header",
		":authority",
		"bad:header",
		"ä",
	} {
		for _, value := range []string{header, strings.ToLower(header)} {
			rule.Header = value
			if _, err := rule.Normalized(); err == nil {
				t.Errorf("accepted header %q", value)
			}
		}
	}

	rule.Header = "x-api-key"
	if got, err := rule.Normalized(); err != nil || got.Header != "X-Api-Key" {
		t.Errorf("canonical header: %+v %v", got, err)
	}

	rule.Header = "X-!#$%&'*+-.^_`|~"
	if _, err := rule.Normalized(); err != nil {
		t.Errorf("valid token: %v", err)
	}

	rule = want
	for _, template := range []string{
		"literal",
		"{secret}{secret}",
		"Bearer {secret}\n",
		"{secret}\r",
		"{secret}\x00",
		"{secret}\x7f",
		"{secret}\t",
		strings.Repeat("a",
			32761) + "{secret}",
	} {
		rule.Template = template
		if _, err := rule.Normalized(); err == nil {
			t.Errorf("accepted invalid template of length %d", len(template))
		}
	}

	rule.Template = strings.Repeat("a", 32760) + "{secret}"
	if _, err := rule.Normalized(); err != nil {
		t.Errorf("32 KiB template: %v", err)
	}

	for _, name := range []string{"a", "0", strings.Repeat("a", 63), "a_b-c"} {
		if err := vm.ValidateSecretName(name); err != nil {
			t.Errorf("name %q: %v", name, err)
		}
	}

	for _, name := range []string{"", "A", "a/b", "../a", "-a", "_a", strings.Repeat("a", 64)} {
		if err := vm.ValidateSecretName(name); err == nil {
			t.Errorf("accepted secret name %q", name)
		}

		rule = want

		rule.Secret = name
		if _, err := rule.Normalized(); err == nil {
			t.Errorf("accepted rule secret %q", name)
		}
	}

	config := validConfig()

	config.Credentials = []vm.Credential{want}
	if err := config.Validate("arm64"); err != nil {
		t.Errorf("valid rule: %v", err)
	}

	config.Credentials = append(config.Credentials, want)
	if err := config.Validate("arm64"); err == nil {
		t.Error("accepted duplicate host")
	}

	config.Credentials = []vm.Credential{want}

	config.Credentials[0].Host = "*.example.com"
	if err := config.Validate("arm64"); err == nil {
		t.Error("accepted invalid config rule")
	}
}

func TestCredentialRejectsInvalidALabel(t *testing.T) {
	t.Parallel()

	rule := vm.Credential{Host: "xn--a.test", Secret: "token"}
	if _, err := rule.Normalized(); err == nil || !strings.Contains(err.Error(), "invalid IDNA A-label") {
		t.Fatalf("invalid A-label did not reach IDNA validation: %v", err)
	}
}
