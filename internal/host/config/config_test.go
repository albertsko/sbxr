package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}

func testStore(t *testing.T) Store {
	t.Helper()

	return Store{Config: t.TempDir(), State: t.TempDir(), Cache: t.TempDir()}
}

func TestXDG(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "cfg"))
	t.Setenv("XDG_STATE_HOME", "relative")
	t.Setenv("XDG_CACHE_HOME", "")

	store, err := Open()
	check(t, err)

	if store.Path("dev") != home+"/cfg/sbxr/vms/dev.yaml" || store.Dir("dev") != home+"/.local/state/sbxr/vms/dev" || store.Cache != home+"/.cache/sbxr" {
		t.Fatalf("unexpected paths: %+v", store)
	}

	_, err = store.List()
	check(t, err)

	files, err := os.ReadDir(home)
	check(t, err)

	if len(files) != 0 {
		t.Fatal("listing created files")
	}
}

const dev = "dev"

func TestSelection(t *testing.T) {
	t.Parallel()

	s := testStore(t)
	if _, err := s.Resolve(""); err == nil || !strings.Contains(err.Error(), "add") {
		t.Fatalf("expected add suggestion, got %v", err)
	}

	check(t, s.Create(Metadata{Name: dev}, Defaults(false), nil))

	name, err := s.Resolve("")
	check(t, err)

	current, err := s.Current()
	check(t, err)

	if name != dev || current != "" {
		t.Fatalf("sole VM: resolved %q, saved %q", name, current)
	}

	check(t, s.Create(Metadata{Name: "other"}, Defaults(true), nil))

	if _, err := s.Resolve(""); err == nil || !strings.Contains(err.Error(), "use NAME") {
		t.Fatalf("expected use suggestion, got %v", err)
	}

	check(t, s.Use("dev"))

	name, err = s.Resolve("other")
	check(t, err)

	if name != "other" {
		t.Fatalf("explicit name resolved to %q", name)
	}

	if _, err := s.Resolve("missing"); err == nil {
		t.Fatal("ignored missing explicit name")
	}

	name, err = s.Resolve("")
	check(t, err)

	if name != dev {
		t.Fatalf("selection changed to %q", name)
	}

	check(t, s.Remove("dev"))

	current, err = s.Current()
	check(t, err)

	if current != "" {
		t.Fatal("selection not cleared")
	}

	check(t, os.WriteFile(filepath.Join(s.State, "current"), []byte("dev"), 0o600))

	if _, err := s.Resolve(""); err == nil {
		t.Fatal("ignored stale selection")
	}
}

func TestInstall(t *testing.T) {
	t.Parallel()

	s := testStore(t)
	meta := Metadata{Name: dev, Source: "archive", Digest: "sha256:abc", Arch: "arm64", Cmd: []string{"ls", "-a"}}
	failure := errors.New("install failed")

	err := s.Create(meta, Defaults(true), func(dir string) error {
		check(t, os.WriteFile(filepath.Join(dir, "disk"), nil, 0o600))

		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("install: %v", err)
	}

	files, err := os.ReadDir(s.Dir(""))
	check(t, err)

	if len(files) != 0 {
		t.Fatal("partial installation left on disk")
	}

	check(t, s.Create(meta, Defaults(true), nil))

	if err := s.Create(meta, Defaults(false), nil); err == nil {
		t.Fatal("replaced existing VM")
	}

	got, settings, err := s.Load(meta.Name)
	check(t, err)

	meta.Disk = "64GiB"
	if !reflect.DeepEqual(got, meta) || settings.Docker {
		t.Fatalf("unexpected metadata or docker setting: %+v, %v", got, settings.Docker)
	}
}

func TestLock(t *testing.T) {
	t.Parallel()

	s := testStore(t)
	check(t, s.Create(Metadata{Name: dev}, Defaults(false), nil))

	lock, err := s.Lock(dev)
	check(t, err)

	running, err := s.Running(dev)
	check(t, err)

	if !running {
		t.Fatal("missed VM lock")
	}

	if other, err := s.Lock(dev); err == nil {
		other.Close()
		t.Fatal("acquired second lock")
	}

	if s.Save(dev, Defaults(true)) == nil || s.Apply(dev) == nil || s.Remove(dev) == nil {
		t.Fatal("modified locked VM")
	}

	check(t, lock.Close())

	running, err = s.Running(dev)
	check(t, err)

	if running {
		t.Fatal("lock survived close")
	}

	check(t, s.Save(dev, Defaults(true)))
	check(t, s.Apply(dev))
	check(t, s.Remove(dev))

	if _, err := s.Running(dev); err == nil {
		t.Fatal("missing VM reported as stopped")
	}
}

const defaultsYAML = `version: 1
cpu: 2
mem: 2GiB
autostart: false
dns: auto
egress: hostnames
private_domains: []
allowed_domains: []
publish: []
docker: true
credentials: []
`

func TestEditLocksCurrentSettings(t *testing.T) {
	t.Parallel()

	s := testStore(t)
	check(t, s.Create(Metadata{Name: dev}, Defaults(false), nil))

	changeMemory := func(settings *Settings) { settings.Mem = "4GiB" }
	check(t, s.Edit(dev, func(settings *Settings) {
		if err := s.Edit(dev, changeMemory); err == nil {
			t.Fatal("concurrent edit succeeded while changing CPU")
		}

		settings.CPU = 3
	}))
	check(t, s.Edit(dev, changeMemory))

	_, settings, err := s.Load(dev)
	check(t, err)

	if settings.CPU != 3 || settings.Mem != "4GiB" {
		t.Fatalf("lost edit: %+v", settings)
	}
}

func TestEditPreservesConcurrentYAML(t *testing.T) {
	t.Parallel()

	s := loginStore(t)
	manual := strings.Replace(defaultsYAML, "cpu: 2", "cpu: 3", 1)

	err := s.Edit(dev, func(settings *Settings) {
		settings.Autostart = true

		check(t, write(s.Path(dev), []byte(manual)))
	})
	if err == nil {
		t.Fatal("accepted conflicting YAML edit")
	}

	check(t, s.CheckLogin(false))
	data, err := os.ReadFile(s.Path(dev))
	check(t, err)
	_, settings, err := s.Load(dev)
	check(t, err)

	if string(data) != manual || !reflect.DeepEqual(settings, Defaults(false)) {
		t.Fatalf("conflict changed desired or applied settings: %s, %+v", data, settings)
	}
}

func TestEdits(t *testing.T) {
	t.Parallel()

	s := testStore(t)
	check(t, s.Create(Metadata{Name: dev}, Defaults(false), nil))

	data, err := os.ReadFile(s.Path("dev"))
	check(t, err)

	if string(data) != defaultsYAML {
		t.Fatalf("unexpected defaults:\n%s", data)
	}

	for _, invalid := range []string{
		defaultsYAML + "unknown: true\n",
		defaultsYAML + "cpu: 4\n",
		defaultsYAML + "---\n" + defaultsYAML,
		strings.Replace(defaultsYAML, "version: 1", "version: 2", 1),
		strings.Replace(defaultsYAML, "cpu: 2", "cpu: 1.5", 1),
		strings.Replace(defaultsYAML, "credentials: []", "credentials:\n  - host: example.com\n    command: [/bin/false]", 1),
	} {
		check(t, os.WriteFile(s.Path("dev"), []byte(invalid), 0o600))

		if err := s.Apply("dev"); err == nil {
			t.Fatalf("applied invalid settings:\n%s", invalid)
		}
	}

	edit := strings.Replace(defaultsYAML, "2GiB", "1024M", 1)
	check(t, os.WriteFile(s.Path("dev"), []byte(edit), 0o600))

	if err := s.Save("dev", Defaults(false)); err == nil {
		t.Fatal("overwrote pending edits")
	}

	_, settings, err := s.Load("dev")
	check(t, err)

	if !reflect.DeepEqual(settings, Defaults(false)) {
		t.Fatalf("applied settings changed: %+v", settings)
	}

	check(t, s.Apply("dev"))

	_, settings, err = s.Load("dev")
	check(t, err)

	pending, err := s.Pending("dev")
	check(t, err)

	if settings.Mem != "1GiB" || pending {
		t.Fatalf("mem %q, pending %v", settings.Mem, pending)
	}

	settings.AllowedDomains = []string{"z.test", "a.test"}
	settings.Mem = "1536mIb"
	check(t, s.Save("dev", settings))

	_, settings, err = s.Load("dev")
	check(t, err)

	if settings.Mem != "1536MiB" || !slices.Equal(settings.AllowedDomains, []string{"a.test", "z.test"}) {
		t.Fatalf("unexpected CLI settings: %+v", settings)
	}
}

func TestValidation(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"a", "1", "d-3", strings.Repeat("x", 63)} {
		check(t, ValidateName(name))
	}

	for _, name := range []string{"", "../dev", "A", "d_v", "-a", "a-", "é", strings.Repeat("x", 64)} {
		if ValidateName(name) == nil {
			t.Errorf("accepted name %q", name)
		}
	}

	for _, size := range []string{"0G", "-1M", "2", "1.5G", "1GB", "8589934592GiB", "18446744073709551616M"} {
		if _, err := ParseSize(size); err == nil {
			t.Errorf("accepted size %q", size)
		}
	}

	settings := Defaults(false)
	settings.Publish = []string{"8080:80", "8080:53/udp"}
	check(t, settings.Validate())

	for _, spec := range []string{"127.0.0.1:8080:81/tcp", "0.0.0.0:8080:80", "1:65536", "0:1", "1:1/http"} {
		settings.Publish = []string{"8080:80", spec}
		if settings.Validate() == nil {
			t.Errorf("accepted mapping %q", spec)
		}
	}

	for _, cpu := range []int{0, -1, 256} {
		settings = Defaults(false)
		settings.CPU = cpu

		if settings.Validate() == nil {
			t.Errorf("accepted cpu %d", cpu)
		}
	}

	settings = Defaults(false)
	settings.Mem = "4294967296M"

	if settings.Validate() == nil {
		t.Fatal("accepted oversized memory")
	}
}
