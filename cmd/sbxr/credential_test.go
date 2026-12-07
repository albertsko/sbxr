package main

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/vm"
)

const (
	credentialTCP           = "tcp"
	credentialHostA         = "a.example"
	credentialHostB         = "b.example"
	credentialSubcommand    = "cred"
	credentialAdd           = "add"
	credentialVM            = "alpha"
	credentialHostFlag      = "--host"
	credentialSecretFlag    = "--secret"
	credentialMissingSecret = "missing-secret"
	credentialMissingVM     = "missing"
)

func TestCredentialCommandsPreserveConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_RUNTIME_DIR", credentialRuntimeDir(t))

	store, err := commandStore()
	if err != nil {
		t.Fatal(err)
	}

	before := vm.DefaultConfig(vm.Image{Ref: "fixture", Digest: "sha256:" + strings.Repeat("a", 64)}, runtime.GOARCH)
	before.Ports = []vm.Port{{HostAddr: "::1", HostPort: 8080, GuestPort: 80, Proto: credentialTCP}}

	before.Image.Config.Cmd = []string{"keep", "args"}
	if err := store.Create(credentialVM, before, func(string, *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}

	before, err = store.Read(credentialVM)
	if err != nil {
		t.Fatal(err)
	}

	for _, host := range []string{"z.example", credentialHostA} {
		if err := run(
			[]string{
				"vm",
				credentialSubcommand,
				credentialAdd,
				credentialVM,
				credentialHostFlag,
				host,
				credentialSecretFlag,
				credentialMissingSecret,
			},
			io.Discard,
			io.Discard,
		); err != nil {
			t.Fatal(err)
		}
	}

	after, err := store.Read(credentialVM)
	if err != nil {
		t.Fatal(err)
	}

	rules := after.Credentials

	after.Credentials = before.Credentials
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("unrelated config changed: %+v", after)
	}

	if len(rules) != 2 || rules[0].Header != "Authorization" || rules[0].Template != "Bearer {secret}" {
		t.Fatalf("defaults: %+v", rules)
	}

	var output bytes.Buffer
	if err := run([]string{"vm", credentialSubcommand, "ls", credentialVM}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}

	want := "HOST HEADER TEMPLATE SECRET " +
		"a.example Authorization Bearer {secret} missing-secret " +
		"z.example Authorization Bearer {secret} missing-secret"
	if strings.Join(strings.Fields(output.String()), " ") != want {
		t.Fatalf("table = %q", output.String())
	}

	output.Reset()

	if err := run([]string{"vm", credentialSubcommand, "ls", credentialVM, "--json"}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}

	var listed []vm.Credential
	if err := json.Unmarshal(output.Bytes(), &listed, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(listed, []vm.Credential{rules[1], rules[0]}) {
		t.Fatalf("JSON = %s", output.String())
	}

	for _, args := range [][]string{
		{
			credentialAdd, credentialVM, credentialHostFlag, credentialHostA,
			credentialSecretFlag, credentialMissingSecret,
		},
		{
			credentialAdd, credentialMissingVM, credentialHostFlag, credentialHostA,
			credentialSecretFlag, credentialMissingSecret,
		},
		{credentialAdd, credentialVM, credentialSecretFlag, credentialMissingSecret},
		{credentialAdd, credentialVM, credentialHostFlag, credentialHostB},
		{"ls", credentialMissingVM},
		{"rm", credentialMissingVM, credentialHostA},
	} {
		if err := run(append([]string{"vm", credentialSubcommand}, args...), io.Discard, io.Discard); err == nil {
			t.Errorf("accepted %v", args)
		}
	}

	lock, err := store.Lock(credentialVM)
	if err != nil {
		t.Fatal(err)
	}

	err = run([]string{"vm", credentialSubcommand, "rm", credentialVM, credentialHostA}, io.Discard, io.Discard)

	lock.Close()

	if err == nil || !strings.Contains(err.Error(), "stop it first") {
		t.Fatalf("busy: %v", err)
	}

	for range 2 {
		if err := run(
			[]string{"vm", credentialSubcommand, "rm", credentialVM, credentialHostA},
			io.Discard,
			io.Discard,
		); err != nil {
			t.Fatal(err)
		}
	}

	if err := run(
		[]string{
			"vm",
			credentialSubcommand,
			credentialAdd,
			credentialVM,
			credentialHostFlag,
			credentialHostB,
			credentialSecretFlag,
			"token",
			"--header",
			"x-api-key",
			"--template",
			"prefix-{secret}-suffix",
		},
		io.Discard,
		io.Discard,
	); err != nil {
		t.Fatal(err)
	}

	after, err = store.Read(credentialVM)
	if err != nil {
		t.Fatal(err)
	}

	if len(after.Credentials) != 2 ||
		after.Credentials[1] != (vm.Credential{
			Host: credentialHostB, Header: "X-Api-Key",
			Template: "prefix-{secret}-suffix", Secret: "token",
		}) {
		t.Fatalf("custom rule: %+v", after.Credentials)
	}
}

//nolint:paralleltest // Check the saved bytes after both list commands complete.
func TestCredentialListDefaults(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_RUNTIME_DIR", credentialRuntimeDir(t))

	store, err := commandStore()
	if err != nil {
		t.Fatal(err)
	}

	config := vm.DefaultConfig(
		vm.Image{Ref: "credential-list", Digest: "sha256:" + strings.Repeat("a", 64)},
		runtime.GOARCH,
	)

	config.Credentials = []vm.Credential{{Host: credentialHostA, Secret: credentialMissingSecret}}
	if err := store.Create(credentialVM, config, func(string, *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(store.State, "vms", credentialVM, "vm.json")

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			args := []string{"vm", credentialSubcommand, "ls", credentialVM}
			if format == "json" {
				args = append(args, "--json")
			}

			var output bytes.Buffer
			if err := run(args, &output, io.Discard); err != nil {
				t.Fatal(err)
			}

			if format == "text" {
				want := "HOST HEADER TEMPLATE SECRET a.example Authorization Bearer {secret} missing-secret"
				if strings.Join(strings.Fields(output.String()), " ") != want {
					t.Errorf("table = %q", output.String())
				}

				return
			}

			var got []vm.Credential
			if err := json.Unmarshal(output.Bytes(), &got, json.RejectUnknownMembers(true)); err != nil {
				t.Fatal(err)
			}

			want := []vm.Credential{
				{
					Host:     credentialHostA,
					Header:   "Authorization",
					Template: "Bearer {secret}",
					Secret:   credentialMissingSecret,
				},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("JSON = %s", output.String())
			}
		})
	}

	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("listing changed saved definition: %v", err)
	}
}

func credentialRuntimeDir(t *testing.T) string {
	t.Helper()
	//nolint:usetesting // macOS Unix socket validation requires a short isolated runtime path.
	root, err := os.MkdirTemp("/tmp", "sx-cred-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})

	return root
}
