//go:build linux

package unit

import (
	"log/slog"
	"os"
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
