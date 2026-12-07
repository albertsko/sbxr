//go:build linux

package unit

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSystemdUnitLifetimeSettings(t *testing.T) {
	t.Parallel()

	executable := filepath.Join(t.TempDir(), "sbxr tools", "bin", "sbxr")
	if err := os.MkdirAll(filepath.Dir(executable), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(executable, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}

	manager, err := New(Options{
		Executable: executable,
		Home:       t.TempDir(),
		ConfigHome: filepath.Join(t.TempDir(), "config"),
		StateHome:  filepath.Join(t.TempDir(), "state"),
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	content := string(manager.systemdUnit())
	logPath := filepath.ToSlash(manager.logPath())

	for _, required := range []string{
		"Type=exec",
		`ExecStart="` + executable + `" __daemon`,
		"Restart=on-failure",
		"KillMode=process",
		"TimeoutStopSec=30s",
		"UMask=0077",
		`StandardOutput=append:` + systemdEscapePath(logPath),
		`StandardError=append:` + systemdEscapePath(logPath),
	} {
		if !strings.Contains(content, required) {
			t.Errorf("systemd unit lacks %q:\n%s", required, content)
		}
	}
}

func TestSystemdEscapePath(t *testing.T) {
	t.Parallel()

	const (
		path     = "/tmp/sbxr log%\"\\"
		expected = `/tmp/sbxr\x20log%%\x22\x5c`
	)

	if actual := systemdEscapePath(path); actual != expected {
		t.Fatalf("systemdEscapePath(%q) = %q, want %q", path, actual, expected)
	}
}

func TestSystemdExecutableEscaping(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ name, want string }{
		{"sbxr space", `ExecStart="%s/sbxr space" __daemon`},
		{"sbxr$dollar", `ExecStart=:"%s/sbxr$dollar" __daemon`},
		{"sbxr%percent", `ExecStart="%s/sbxr%%percent" __daemon`},
	} {
		root := t.TempDir()

		executable := filepath.Join(root, test.name)
		if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}

		manager, err := New(
			Options{Executable: executable, Home: root, Environment: map[string]string{"HOME": "/tmp/home$money%rate"}},
		)
		if err != nil {
			t.Fatal(err)
		}

		content := manager.systemdUnit()

		want := strings.ReplaceAll(test.want, "%s", root)
		if !strings.Contains(string(content), want) {
			t.Fatalf("missing escaped executable %q in %s", want, content)
		}

		if !strings.Contains(string(content), `Environment="HOME=/tmp/home$money%%rate"`) {
			t.Fatalf("environment expansion corrupted: %s", content)
		}

		path := filepath.Join(root, "sbxr.service")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}

		command := exec.CommandContext(t.Context(), "systemd-analyze", "--user", "verify", path)

		command.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+root)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("systemd rejected generated unit: %v: %s", err, output)
		}
	}
}

func TestSystemdInstallRejectsUnsupportedPath(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"sbxr'quote", "sbxr\"quote", `sbxr\backslash`, "sbxr\ttab"} {
		root := t.TempDir()

		executable := filepath.Join(root, name)
		if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}

		manager, err := New(Options{Executable: executable, Home: root})
		if err != nil {
			t.Fatal(err)
		}

		if err := manager.Install(t.Context()); err == nil || !strings.Contains(err.Error(), "plain path") {
			t.Fatalf("install unsupported path: %v", err)
		}

		if _, err := os.Stat(manager.Path()); !os.IsNotExist(err) {
			t.Fatalf("invalid unit was installed: %v", err)
		}
	}
}

func TestSystemdManagerFailure(t *testing.T) {
	root := t.TempDir()

	control := filepath.Join(root, "systemctl")
	if err := os.WriteFile(
		control,
		[]byte("#!/bin/sh\nprintf 'Failed to connect to bus' >&2\nexit 1\n"),
		0o700,
	); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", root)

	manager, err := New(Options{Executable: "/bin/sh", Home: root})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := manager.Status(t.Context()); err == nil || !strings.Contains(err.Error(), "Failed to connect to bus") {
		t.Fatalf("manager failure = %v", err)
	}
}
