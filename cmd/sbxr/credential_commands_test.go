package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/api"
)

const testCommandValue = "printf value"

func TestCredentialAddRuleSources(t *testing.T) {
	t.Parallel()

	secretPath := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(secretPath, []byte("not-a-real-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		options credentialAddOptions
		kind    string
	}{
		{
			name: testCredentialKeychain,
			options: credentialAddOptions{
				source:          testCredentialKeychain,
				keychain:        "/Users/example/Library/Keychains/login.keychain-db",
				keychainService: "dev.sbxr.test",
				keychainAccount: "account",
			},
			kind: testCredentialKeychain,
		},
		{
			name: "command",
			options: credentialAddOptions{
				commandArgv:    []string{"/bin/sh", "-c", testCommandValue},
				commandTimeout: "2s",
			},
			kind: "command",
		},
		{
			name:    testCredentialFile,
			options: credentialAddOptions{file: secretPath},
			kind:    testCredentialFile,
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			options := testCase.options
			options.domain = "api.example.com"
			options.header = "Authorization"
			options.template = "Bearer {secret}"
			options.ttl = "10m"

			rule, err := options.rule("example")
			if err != nil {
				t.Fatal(err)
			}

			if rule.Source.Kind != testCase.kind {
				t.Fatalf("source kind = %q, want %q", rule.Source.Kind, testCase.kind)
			}

			if rule.TTL == nil || *rule.TTL != "10m" {
				t.Fatalf("TTL = %v, want 10m", rule.TTL)
			}
		})
	}
}

func TestCredentialAddRuleRejectsBracedSecret(t *testing.T) {
	t.Parallel()

	options := credentialAddOptions{template: "Bearer {{secret}}"}

	_, err := options.rule("example")
	if err == nil || !strings.Contains(err.Error(), "uses {{secret}}; write {secret} instead") {
		t.Fatalf("rule() error = %v, want the {{secret}} rejection", err)
	}
}

func TestCredentialAddRuleRejectsAmbiguousSourceFlags(t *testing.T) {
	t.Parallel()

	tests := []credentialAddOptions{
		{},
		{file: "/not-used/value", commandArgv: []string{"/bin/sh"}},
		{file: "/not-used/value", commandTimeout: "1s"},
		{keychainService: "service"},
	}
	for _, options := range tests {
		if _, err := options.rule("example"); err == nil {
			t.Fatalf("rule accepted options %+v", options)
		}
	}
}

func TestCredentialAddRuleResolvesCommandExecutable(t *testing.T) {
	t.Parallel()

	options := credentialAddOptions{
		commandArgv: []string{"sh", "-c", testCommandValue},
	}

	rule, err := options.rule("example")
	if err != nil {
		t.Fatal(err)
	}

	if !filepath.IsAbs(rule.Source.Argv[0]) {
		t.Fatalf("command executable is not absolute: %q", rule.Source.Argv[0])
	}

	if !slices.Equal(rule.Source.Argv[1:], []string{"-c", testCommandValue}) {
		t.Fatalf("command arguments = %q", rule.Source.Argv[1:])
	}
}

func TestCredentialAddRejectsRelativeMacOSKeychain(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("absolute keychain selection is a macOS contract")
	}

	t.Parallel()

	_, err := (credentialAddOptions{
		source:          credentialSourceKeychain,
		keychain:        "login.keychain-db",
		keychainService: "dev.sbxr.test",
		keychainAccount: "account",
	}).rule("token")
	if err == nil || !strings.Contains(err.Error(), "absolute legacy keychain path") {
		t.Fatalf("relative keychain error = %v", err)
	}
}

func TestRenderKeychainVerification(t *testing.T) {
	t.Parallel()

	var output bytes.Buffer

	verification := &api.CredentialVerification{
		Verified: false,
		Reason:   "approval_required",
		Message:  "approval denied",
		Notice:   "exact enrollment notice",
		Helper: &api.KeychainHelper{
			Path:     "/opt/sbxr/libexec/sbxr/sbxr-keychain-helper",
			Version:  "1",
			Digest:   "digest",
			Protocol: 1,
		},
	}
	if err := renderKeychainVerification(
		&commandDeps{output: &output},
		&globalFlags{},
		verification,
	); err != nil {
		t.Fatal(err)
	}

	want := strings.Join([]string{
		"Keychain helper: /opt/sbxr/libexec/sbxr/sbxr-keychain-helper",
		"exact enrollment notice",
		"Saved, not verified (approval_required): approval denied",
		"",
	}, "\n")
	if output.String() != want {
		t.Fatalf("keychain verification output = %q, want %q", output.String(), want)
	}
}

func TestWritePublicBundle(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "ca.pem")
	bundle := []byte("public bundle\n")

	written, err := writePublicBundle(path, bundle)
	if err != nil {
		t.Fatal(err)
	}

	if written != path {
		t.Fatalf("written path = %q, want %q", written, path)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, bundle) {
		t.Fatalf("bundle = %q, want %q", got, bundle)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if gotMode := info.Mode().Perm(); gotMode != 0o644 {
		t.Fatalf("bundle mode = %o, want 644", gotMode)
	}
}
