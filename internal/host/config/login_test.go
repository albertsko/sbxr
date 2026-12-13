package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLoginRegistration(t *testing.T) {
	const second = "second"

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "a & b"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))

	s, err := Open()
	check(t, err)

	path := filepath.Join(home, "Library", "LaunchAgents", loginLabel+".plist")
	if runtime.GOOS == "darwin" && s.loginPath != path {
		t.Fatalf("unexpected LaunchAgent path %q", s.loginPath)
	}

	if runtime.GOOS == "linux" && s.loginPath != filepath.Join(home, "a & b", "systemd", "user", loginUnit) {
		t.Fatalf("unexpected systemd unit path %q", s.loginPath)
	}

	s.loginPath = path
	check(t, s.Create(Metadata{Name: dev}, Defaults(false), nil))
	check(t, s.Create(Metadata{Name: second}, Defaults(false), nil))

	settings := Defaults(false)
	settings.Autostart = true
	check(t, s.Save(dev, settings))
	check(t, s.CheckLogin(true))

	data, err := os.ReadFile(s.loginPath)
	check(t, err)

	for _, field := range []string{
		"<string>_owner</string>", "<string>--login</string>", "<key>RunAtLoad</key><true/>",
		"<key>XDG_CONFIG_HOME</key><string>" + home + "/a &amp; b</string>",
		"<key>XDG_STATE_HOME</key><string>" + home + "/state</string>",
		"<key>XDG_CACHE_HOME</key><string>" + home + "/cache</string>",
	} {
		if !strings.Contains(string(data), field) {
			t.Errorf("missing %q in %s", field, data)
		}
	}

	check(t, os.Remove(s.loginPath))

	if s.CheckLogin(true) == nil {
		t.Fatal("missing login job reported as healthy")
	}

	check(t, s.Apply(dev))
	restored, err := os.ReadFile(s.loginPath)
	check(t, err)

	if string(restored) != string(data) {
		t.Fatal("apply did not repair registration")
	}

	check(t, s.Save(second, settings))
	check(t, s.Save(dev, Defaults(false)))
	_, err = os.Stat(s.loginPath)
	check(t, err)

	// A pending edit must not keep the registration alive.
	raw, err := encode(settings)
	check(t, err)
	check(t, write(s.Path(dev), raw))
	check(t, s.Remove(second))

	if _, err := os.Stat(s.loginPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("registration after last removal: %v", err)
	}

	check(t, s.Apply(dev))
	_, err = os.Stat(s.loginPath)
	check(t, err)
	check(t, s.Save(dev, Defaults(false)))

	if _, err := os.Stat(s.loginPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("registration after disabling autostart: %v", err)
	}
}

func loginStore(t *testing.T) Store {
	t.Helper()

	s := testStore(t)
	s.loginPath = filepath.Join(t.TempDir(), loginLabel+".plist")
	check(t, s.Create(Metadata{Name: dev}, Defaults(false), nil))

	return s
}

func TestLoginFailure(t *testing.T) {
	t.Parallel()

	s := loginStore(t)
	check(t, s.Use(dev))
	check(t, os.MkdirAll(s.loginPath, 0o700))

	settings := Defaults(false)
	settings.Autostart = true

	if s.Save(dev, settings) == nil {
		t.Fatal("save ignored registration failure")
	}

	pending, err := s.Pending(dev)
	check(t, err)

	if pending {
		t.Fatal("failed save changed desired settings")
	}

	raw, err := encode(settings)
	check(t, err)
	check(t, write(s.Path(dev), raw))

	if s.Apply(dev) == nil || s.Remove(dev) == nil {
		t.Fatal("ignored registration failure")
	}

	_, current, err := s.Load(dev)
	check(t, err)
	selected, err := s.Current()
	check(t, err)
	pending, err = s.Pending(dev)
	check(t, err)

	if current.Autostart || !pending || selected != dev {
		t.Fatal("registration failure changed applied settings, pending edits or selection")
	}
}

func TestLoginRollback(t *testing.T) {
	t.Parallel()

	s := loginStore(t)
	settings := Defaults(false)
	settings.Autostart = true
	check(t, s.Save(dev, settings))
	check(t, os.Remove(s.Path(dev)))
	check(t, os.Mkdir(s.Path(dev), 0o700))
	check(t, write(filepath.Join(s.Path(dev), "block"), nil))

	if s.Remove(dev) == nil {
		t.Fatal("expected removal to fail")
	}

	_, err := os.Stat(s.loginPath)
	check(t, err)
}
