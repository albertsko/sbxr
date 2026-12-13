package credential

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/host/config"
)

const (
	host     = "api.example.com"
	variable = "SBXR_TEST_TOKEN"
	vm       = "dev"
)

func install(t *testing.T) config.Store {
	t.Helper()

	store := config.Store{Config: t.TempDir(), State: t.TempDir()}
	if err := store.Create(config.Metadata{Name: vm}, config.Defaults(false), nil); err != nil {
		t.Fatal(err)
	}

	return store
}

func run(t *testing.T, store config.Store, args ...string) string {
	t.Helper()

	var out bytes.Buffer

	if err := Run(t.Context(), store, args, &out); err != nil {
		t.Fatal(err)
	}

	return out.String()
}

func TestEnvironment(t *testing.T) {
	store := install(t)
	t.Setenv(variable, "")
	run(t, store, "add", "--host", host, "--env", variable)

	if _, err := Capture(store, vm); err == nil {
		t.Fatal("accepted empty value")
	}

	t.Setenv(variable, "fixture-secret")

	env, err := Capture(store, vm)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv(variable, "changed")

	r, err := New(store, vm, env)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := New(store, vm, nil); err == nil {
		t.Fatal("used the owner's environment")
	}

	clear(env)

	header, value, err := r.Resolve(t.Context(), host)
	if err != nil || header != "Authorization" || value != "Bearer fixture-secret" {
		t.Fatal("did not preserve the start caller's value")
	}

	if r.Has("sub."+host) || r.Has(strings.ToUpper(host)) {
		t.Fatal("approved a different host")
	}

	list := run(t, store, "ls", "--json")
	if !strings.Contains(list, variable) || strings.Contains(list, "fixture-secret") {
		t.Fatal("expected only a reference")
	}

	run(t, store, "rm", host)

	if run(t, store, "ls", vm, "--json") != "[]\n" {
		t.Fatal("expected empty list")
	}
}

func TestCommand(t *testing.T) { //nolint:paralleltest // Forking the provider can keep another test's VM lock alive until exec.
	store := install(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "test provider")
	data := filepath.Join(dir, "data")
	script := `#!/bin/sh
IFS= read -r value < "$1" || exit 1
printf '%s\n' "$value"
if [ "$value" = "fail" ]; then
  echo sensitive >&2
  exit 1
fi
`

	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	command := `"` + path + `" "` + data + `" 'literal $HOME' escaped\ space`
	run(t, store, "add", vm, "--host", host, "--command", command, "--header", "X-Key", "--template", "{secret}")

	grants, err := store.ApprovedCredentials(vm)
	if err != nil || len(grants) != 1 || !slices.Equal(grants[0].Command, []string{path, data, "literal $HOME", "escaped space"}) {
		t.Fatal("unexpected approved argv")
	}

	r, err := New(store, vm, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, next := range []string{"first", "second", "fail"} {
		if err := os.WriteFile(data, []byte(next+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		header, value, err := r.Resolve(t.Context(), host)
		if next == "fail" {
			if err == nil || strings.Contains(err.Error(), "sensitive") || value != "" || header != "" {
				t.Fatal("failed command disclosed data or reused a stale value")
			}

			continue
		}

		if err != nil || header != "X-Key" || value != next {
			t.Fatal("expected fresh command output")
		}
	}
}

func TestApprovalIsolation(t *testing.T) {
	t.Parallel()

	store := install(t)
	run(t, store, "add", "--host", host, "--env", variable)

	_, settings, err := store.Load(vm)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.Create(config.Metadata{Name: "other"}, settings, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := store.ApprovedCredentials("other"); err == nil {
		t.Fatal("accepted copied settings without approval")
	}

	raw, err := os.ReadFile(store.Path(vm))
	if err != nil {
		t.Fatal(err)
	}

	changed := bytes.Replace(raw, []byte(host), []byte("other.example.com"), 1)
	if err := os.WriteFile(store.Path(vm), changed, 0o600); err != nil {
		t.Fatal(err)
	}

	if store.Apply(vm) == nil || Run(t.Context(), store, []string{"rm", vm, host}, io.Discard) == nil {
		t.Fatal("accepted or overwrote pending credential edits")
	}

	grants, err := store.ApprovedCredentials(vm)
	if err != nil || len(grants) != 1 || grants[0].Host != host {
		t.Fatal("pending YAML changed approved host")
	}

	if err := os.WriteFile(filepath.Join(store.Dir(vm), "applied.yaml"), changed, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := store.ApprovedCredentials(vm); err == nil {
		t.Fatal("accepted modified applied settings")
	}
}

func TestRejectInvalidGrants(t *testing.T) {
	t.Parallel()

	store := install(t)
	reject := func(args ...string) {
		t.Helper()

		err := Run(t.Context(), store, append([]string{"add"}, args...), io.Discard)
		if err == nil {
			t.Fatalf("accepted invalid grant %q", args)
		}

		if errors.Is(err, unix.EWOULDBLOCK) {
			t.Fatalf("unexpected lock contention for %q: %v", args, err)
		}
	}

	const (
		destination = "--host"
		env         = "--env"
	)

	for _, args := range [][]string{
		{destination, host, env, "BAD=VALUE"},
		{destination, host, env, variable, "--command", "no"},
		{destination, host, "--command", `"`},
		{destination, host, env, variable, "--header", "Host"},
		{destination, host, env, variable, "--template", "{secret}\r\nOther: x"},
		{destination, "*.example.com", env, variable},
		{destination, "API.example.com", env, variable},
	} {
		reject(args...)
	}

	settings := config.Defaults(false)
	settings.Autostart = true

	if err := store.Save(vm, settings); err != nil {
		t.Fatal(err)
	}

	reject(destination, host, env, variable)

	if run(t, store, "ls", "--json") != "[]\n" {
		t.Fatal("failed edits changed grants")
	}
}
