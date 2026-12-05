package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/albertsko/sbxr/internal/local/config"
)

func TestContinuityDropsUnexpiredCredentials(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	//nolint:usetesting // Credential checks reject world-writable ancestors such as /tmp.
	root, err := os.MkdirTemp(
		home,
		".sbxr-continuity-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})

	dir, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "value")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}

	actor := new(host)
	actor.effective = new(config.EffectiveHost)
	actor.effective.Credentials.Value = []config.Credential{{
		Name: "test", Domain: "test.example", Header: "Authorization", Template: "Bearer {secret}",
		Source: config.CredentialSource{Keychain: nil, Command: nil, File: &config.FileSource{Path: path}},
		TTL:    new(config.Duration("1h")),
	}}

	actor.credentialManager, err = newCredentialManager("test")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = actor.credentialManager.Close() })

	if err := actor.invalidateContinuityCredentialsLocked(); err != nil {
		t.Fatal(err)
	}

	before := actor.credentialGeneration
	resolve := func(want string) {
		t.Helper()

		headers, err := actor.credentialManager.ResolveOrigin(t.Context(), "test.example", actor.credentialGeneration)
		if err != nil || headers["Authorization"] != want {
			t.Fatalf("credential lookup did not return expected revision: %v", err)
		}
	}
	resolve("Bearer before")

	if err := os.WriteFile(path, []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}

	resolve("Bearer before")

	if err := actor.invalidateContinuityCredentialsLocked(); err != nil {
		t.Fatal(err)
	}

	if _, err := actor.credentialManager.ResolveOrigin(t.Context(), "test.example", before); err == nil {
		t.Fatal("previous credential generation remained valid")
	}

	resolve("Bearer after")
}
