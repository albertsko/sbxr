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

func TestAutostartPreservesConfig(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	created := config()
	created.Ports = []vm.Port{{HostAddr: "127.0.0.1", HostPort: 5353, GuestPort: 53, Proto: "udp"}}
	created.Credentials = []vm.Credential{{Host: "registry.example", Secret: "registry-token"}}

	created.Image.Config.Env = []string{"KEEP=value"}
	if err := s.Create("alpha", created, noInstall); err != nil {
		t.Fatal(err)
	}

	before, err := s.Read("alpha")
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := s.SetAutostart("alpha", true); err != nil {
			t.Fatal(err)
		}
	}

	afterOn, err := s.Read("alpha")
	if err != nil {
		t.Fatal(err)
	}

	if !afterOn.Autostart {
		t.Fatal("autostart stayed off")
	}

	afterOn.Autostart = before.Autostart
	if !reflect.DeepEqual(afterOn, before) {
		t.Fatalf("unrelated config changed: %+v", afterOn)
	}

	path := filepath.Join(s.State, "vms", "alpha", "vm.json")

	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	lock, err := s.Lock("alpha")
	if err != nil {
		t.Fatal(err)
	}

	err = s.SetAutostart("alpha", false)

	lock.Close()

	if !errors.Is(err, vmstore.ErrBusy) || !strings.Contains(err.Error(), "stop it first") {
		t.Fatalf("autostart while VM locked: %v", err)
	}

	unchanged, err := os.ReadFile(path)
	if err != nil || string(unchanged) != string(saved) {
		t.Fatalf("busy autostart changed config: %v", err)
	}

	for range 2 {
		if err := s.SetAutostart("alpha", false); err != nil {
			t.Fatal(err)
		}
	}

	afterOff, err := s.Read("alpha")
	if err != nil || !reflect.DeepEqual(afterOff, before) {
		t.Fatalf("off config: %+v %v", afterOff, err)
	}

	if err := s.SetAutostart("missing", true); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing VM: %v", err)
	}
}
