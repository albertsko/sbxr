package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	configCommand   = "config"
	jsonFlag        = "--json"
	credentialKey   = "SBXR_TEST_CREDENTIAL"
	credentialValue = "disposable-fixture-value"
)

func TestLoginUsesOnlyAppliedSettings(t *testing.T) {
	t.Parallel()

	const (
		auto   = "automatic"
		manual = "manual"
	)

	cli := lifecycle(t, auto, manual)
	cli.run(t, 0, configCommand, auto, "--autostart")
	cli.run(t, 0, "doctor", jsonFlag)

	path := filepath.Join(cli.root, "config", "sbxr", "vms", auto+".yaml")
	if err := os.WriteFile(path, []byte("version: invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cli.run(t, 1, "doctor")
	cli.run(t, 0, "_owner", "--login")
	cli.probe(t, auto, "login", "login")
	cli.run(t, 1, execCommand, manual, "--", probePath)
	cli.run(t, 0, "_owner", "--login")
	cli.probe(t, auto, "login")
}

func TestCredentialBootCA(t *testing.T) {
	t.Parallel()

	const name = "trust"

	cli := lifecycle(t, name)
	cli.env = append(cli.env, credentialKey+"="+credentialValue)
	cli.run(t, 0, "cred", "add", name, "--host", "test.example", "--env", credentialKey)

	boot := func() string {
		t.Helper()

		cli.run(t, 0, "start", name)

		key := strings.TrimSpace(cli.run(t, 0, execCommand, name, "--", probePath, "credential", credentialKey))
		if digest, err := hex.DecodeString(key); err != nil || len(digest) != sha256.Size {
			t.Fatal("expected a boot CA public key fingerprint")
		}

		cli.probe(t, name, key, "credential", credentialKey)

		return key
	}

	first := boot()

	cli.run(t, 0, "stop", name)

	if boot() == first {
		t.Fatal("second boot reused the first boot's CA key")
	}
}

func TestCredentialScope(t *testing.T) {
	t.Parallel()

	const (
		name = "credentials"
		host = "test.example"
	)

	cli := lifecycle(t, name)
	cli.env = append(cli.env, credentialKey+"=")
	cli.run(t, 0, "cred", "add", name, "--host", host, "--env", credentialKey)
	cli.run(t, 1, configCommand, name, "--autostart")
	cli.run(t, 1, "start", name)
	cli.env = append(cli.env, credentialKey+"="+credentialValue)
	cli.run(t, 0, "start", name)

	for _, args := range [][]string{{"cred", "ls", jsonFlag}, {configCommand, jsonFlag}, {"logs"}, {"status", jsonFlag}} {
		if strings.Contains(cli.run(t, 0, args...), credentialValue) {
			t.Errorf("%s exposed the provider value", args[0])
		}
	}

	cli.run(t, 0, "stop", name)
	path := filepath.Join(cli.root, "backup")
	cli.run(t, 0, "export", path)

	if !strings.Contains(cli.run(t, 0, "import", path, "copy"), host) {
		t.Fatal("import did not report dropped host")
	}

	if got := strings.TrimSpace(cli.run(t, 0, "cred", "ls", "copy", jsonFlag)); got != "[]" {
		t.Fatalf("imported credentials: %s", got)
	}
}
