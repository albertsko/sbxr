package runtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/host/config"
)

func TestDoctorDiskTools(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)

	tools := []string{"debugfs", "mke2fs"}
	for _, name := range tools {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	checks := make(map[string]diagnosis)
	for _, d := range hostChecks(t.Context()) {
		checks[d.Name] = d
	}

	for _, name := range tools {
		if d := checks[name]; d.Status != "ok" {
			t.Errorf("expected %s on PATH: %+v", name, d)
		}
	}
}

func TestDoctorIdle(t *testing.T) {
	t.Parallel()

	store := addStore(t)
	store.State = filepath.Join(store.State, "state")
	store.Config = filepath.Join(store.Config, "config")
	m := manager{store: store, dir: endpointDir(store.State)}

	for _, d := range m.runtimeChecks(t.Context()) {
		if d.Error != "" {
			t.Errorf("idle check failed: %+v", d)
		}
	}

	var out bytes.Buffer
	if err := m.doctor(t.Context(), []string{"--start"}, &out); err == nil || out.Len() != 0 {
		t.Fatal("expected usage error without output")
	}

	if _, err := os.Lstat(m.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no runtime directory: %v", err)
	}
}

func TestDoctorOfflineExport(t *testing.T) {
	t.Parallel()

	store := addStore(t)
	m := manager{store: store, dir: endpointDir(store.State)}

	if err := store.Create(config.Metadata{Name: addName}, config.Defaults(false), nil); err != nil {
		t.Fatal(err)
	}

	lock, err := store.LockForExport(addName)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	if m.active() {
		t.Error("offline export kept daemon active")
	}

	checks := make(map[string]diagnosis)
	for _, d := range m.runtimeChecks(t.Context()) {
		checks[d.Name] = d
	}

	for _, name := range []string{addName + " owner", "daemon"} {
		if d := checks[name]; d.Status != "absent" || d.Error != "" {
			t.Errorf("expected absent %s during export: %+v", name, d)
		}
	}
}

func TestDoctorDriftAndIndependentOwner(t *testing.T) {
	t.Parallel()

	store := addStore(t)
	m := manager{store: store, dir: endpointDir(store.State)}

	var meta config.Metadata

	meta.Name = "dev"
	if err := store.Create(meta, config.Defaults(false), nil); err != nil {
		t.Fatal(err)
	}

	const edit = "# pending edits\n"
	if err := os.WriteFile(store.Path(meta.Name), []byte(edit), 0o600); err != nil {
		t.Fatal(err)
	}

	lock, err := store.Lock(meta.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()

	if err := ensurePrivate(m.dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(m.dir) }()

	var lc net.ListenConfig

	owner, err := lc.Listen(t.Context(), "unix", endpoint(m.dir, meta.Name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()

	var out bytes.Buffer
	if err := m.doctor(t.Context(), []string{"--json"}, &out); err == nil {
		t.Fatal("expected failed diagnosis")
	}

	var report struct {
		Checks []diagnosis `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}

	checks := make(map[string]diagnosis)
	for _, d := range report.Checks {
		checks[d.Name] = d
	}

	if d := checks["dev config"]; d.Error == "" || !strings.Contains(d.Fix, "--apply") {
		t.Errorf("missing drift diagnosis: %+v", d)
	}

	if d := checks["dev owner"]; d.Status != "reachable" || d.PID != os.Getpid() {
		t.Errorf("expected reachable owner: %+v", d)
	}

	if d := checks["daemon"]; d.Error == "" {
		t.Errorf("expected missing daemon: %+v", d)
	}

	if data, err := os.ReadFile(store.Path(meta.Name)); err != nil || string(data) != edit {
		t.Fatalf("changed pending settings: %q, %v", data, err)
	}
}

func TestDoctorDaemonGreeting(t *testing.T) {
	t.Parallel()

	dir := endpointDir(t.TempDir())
	if err := ensurePrivate(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	path := filepath.Join(dir, "d")

	var lc net.ListenConfig

	listener, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	go func() {
		for _, greeting := range []byte{1, 2} {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			_, _ = conn.Write([]byte{greeting})
			_ = conn.Close()
		}
	}()

	if d := probe(t.Context(), "daemon", path, true, nil); d.Status != "reachable" {
		t.Errorf("expected reachable daemon: %+v", d)
	}

	if d := probe(t.Context(), "daemon", path, true, nil); d.Error == "" {
		t.Errorf("accepted invalid greeting: %+v", d)
	}
}
