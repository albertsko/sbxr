package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func systemdStore(t *testing.T) Store {
	t.Helper()

	root := t.TempDir()

	return Store{
		Config:    filepath.Join(root, "a %h", "sbxr"),
		State:     filepath.Join(root, "state", "sbxr"),
		Cache:     filepath.Join(root, "cache", "sbxr"),
		loginPath: filepath.Join(root, "a %h", "systemd", "user", loginUnit),
	}
}

func TestSystemdRegistration(t *testing.T) {
	t.Parallel()

	const other = "other"

	s := systemdStore(t)
	settings := Defaults(false)
	settings.Autostart = true
	check(t, s.Create(Metadata{Name: dev}, settings, nil))
	check(t, s.CheckLogin(true))

	link := filepath.Join(filepath.Dir(s.loginPath), "default.target.wants", "sbxr-login.service")
	data, err := os.ReadFile(link)
	check(t, err)

	if !strings.Contains(string(data), ` _owner --login`) {
		t.Fatalf("unexpected login command: %s", data)
	}

	check(t, os.Remove(link))

	if s.CheckLogin(true) == nil {
		t.Fatal("missing enablement link reported as healthy")
	}

	check(t, s.Apply(dev))
	check(t, s.CheckLogin(true))
	check(t, os.Remove(s.loginPath))
	check(t, s.Apply(dev))
	check(t, s.CheckLogin(true))

	check(t, s.Create(Metadata{Name: other}, settings, nil))
	check(t, s.Save(dev, Defaults(false)))
	check(t, s.CheckLogin(true))
	check(t, s.Remove(other))
	check(t, s.CheckLogin(false))

	for _, path := range []string{s.loginPath, link} {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("registration after last removal: %s: %v", path, err)
		}
	}
}

func TestSystemdUnit(t *testing.T) {
	t.Parallel()

	s := systemdStore(t)
	unit := string(s.systemdUnit("/a b/%h/$HOME/sbxr"))

	for _, field := range []string{
		`ExecStart=":/a b/%%h/$HOME/sbxr" _owner --login`,
		`Environment="XDG_CONFIG_HOME=` + filepath.Dir(filepath.Dir(s.Config)) + `/a %%h"`,
		`Environment="XDG_STATE_HOME=` + filepath.Dir(s.State) + `"`,
		`Environment="XDG_CACHE_HOME=` + filepath.Dir(s.Cache) + `"`,
		"RemainAfterExit=yes", "SuccessExitStatus=1",
	} {
		if !strings.Contains(unit, field) {
			t.Errorf("missing %q in %s", field, unit)
		}
	}
}

func TestSystemdExecutable(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	root, err := os.Getwd()
	check(t, err)

	bin := filepath.Join(root, "stable %h $HOME")
	check(t, os.Mkdir(bin, 0o700))
	t.Setenv("PATH", bin)

	executable := filepath.Join(root, "sbxr-1")
	check(t, os.WriteFile(executable, nil, 0o700))

	link := filepath.Join(bin, "sbxr")
	check(t, os.Symlink(executable, link))

	for _, invocation := range []string{link, "sbxr", filepath.Join(filepath.Base(bin), "sbxr")} {
		if got := systemdExecutable(executable, []string{invocation}); got != link {
			t.Errorf("invocation %q resolved to %q, want %q", invocation, got, link)
		}
	}

	other := filepath.Join(root, "sbxr-2")
	check(t, os.WriteFile(other, nil, 0o700))
	check(t, os.Remove(link))
	check(t, os.Symlink(other, link))

	unsafe := link + "\nExecStart=other"
	check(t, os.Symlink(executable, unsafe))

	for _, args := range [][]string{nil, {""}, {"missing"}, {"sbxr"}, {link}, {unsafe}, {"bad\x00name"}} {
		if got := systemdExecutable(executable, args); got != executable {
			t.Errorf("invocation %q selected %q instead of the running executable", args, got)
		}
	}
}

func TestSystemdRollback(t *testing.T) {
	t.Parallel()

	s := systemdStore(t)
	check(t, s.Create(Metadata{Name: dev}, Defaults(false), nil))

	link := loginLink(s.loginPath)
	check(t, os.MkdirAll(link, 0o700))

	settings := Defaults(false)
	settings.Autostart = true

	if s.Save(dev, settings) == nil {
		t.Fatal("save ignored a blocked enablement link")
	}

	_, current, err := s.Load(dev)
	check(t, err)

	if current.Autostart {
		t.Fatal("registration failure changed applied settings")
	}

	check(t, os.Remove(link))
	check(t, s.CheckLogin(false))

	failure := errors.New("commit failed")
	fail := func() error { return failure }

	if err := s.withLogin(dev, true, fail); !errors.Is(err, failure) {
		t.Fatalf("enable: %v", err)
	}

	check(t, s.CheckLogin(false))
	check(t, s.Save(dev, settings))

	if err := s.withLogin(dev, false, fail); !errors.Is(err, failure) {
		t.Fatalf("disable: %v", err)
	}

	check(t, s.CheckLogin(true))
}
