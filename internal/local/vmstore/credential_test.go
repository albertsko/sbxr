package vmstore_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

func TestCredentialCommandsPreserveConfig(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	before := config()
	before.Ports = []vm.Port{{HostAddr: "::1", HostPort: 8080, GuestPort: 80, Proto: "tcp"}}
	before.Autostart = true

	before.Image.Config.Env = []string{"KEEP=value"}
	if err := s.Create("alpha", before, noInstall); err != nil {
		t.Fatal(err)
	}

	before, readErr := s.Read("alpha")
	if readErr != nil {
		t.Fatal(readErr)
	}

	rule := vm.Credential{Host: "api.github.com", Secret: "github-token"}
	if err := s.AddCredential("alpha", rule); err != nil {
		t.Fatal(err)
	}

	after, err := s.Read("alpha")
	if err != nil {
		t.Fatal(err)
	}

	want := vm.Credential{
		Host:     "api.github.com",
		Header:   "Authorization",
		Template: "Bearer {secret}",
		Secret:   "github-token",
	}
	if !reflect.DeepEqual(after.Credentials, []vm.Credential{want}) {
		t.Fatalf("rules = %+v", after.Credentials)
	}

	after.Credentials = before.Credentials
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("unrelated config changed: %+v", after)
	}

	path := filepath.Join(s.State, "vms", "alpha", "vm.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.AddCredential("alpha", rule); err == nil {
		t.Error("duplicate add accepted")
	}

	rule.Host = "*.example.com"
	if err := s.AddCredential("alpha", rule); err == nil {
		t.Error("invalid add accepted")
	}

	lock, err := s.Lock("alpha")
	if err != nil {
		t.Fatal(err)
	}

	rule.Host = "second.example.com"

	for _, mutate := range []func() error{
		func() error { return s.AddCredential("alpha", rule) },
		func() error { return s.RemoveCredential("alpha", "api.github.com") },
	} {
		if err := mutate(); !errors.Is(err, vmstore.ErrBusy) || !strings.Contains(err.Error(), "stop it first") {
			t.Errorf("busy mutation: %v", err)
		}
	}

	lock.Close()

	unchanged, err := os.ReadFile(path)
	if err != nil || string(unchanged) != string(data) {
		t.Fatalf("failed mutation changed config: %v", err)
	}

	for range 2 {
		if err := s.RemoveCredential("alpha", "api.github.com"); err != nil {
			t.Fatal(err)
		}
	}

	after, err = s.Read("alpha")
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("remove config: %+v %v", after, err)
	}

	if err := s.AddCredential("missing", rule); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing add: %v", err)
	}

	if err := s.RemoveCredential("missing", rule.Host); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing remove: %v", err)
	}

	if err := s.AddCredential("alpha", rule); err != nil {
		t.Fatal(err)
	}

	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	data = []byte(strings.Replace(string(data), `"secret":"github-token"`, `"secret":"github-token","extra":true`, 1))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Read("alpha"); err == nil {
		t.Fatal("accepted extra credential JSON field")
	}

	if err := s.AddCredential("alpha", want); err == nil {
		t.Fatal("overwrote unknown JSON field")
	}
}
