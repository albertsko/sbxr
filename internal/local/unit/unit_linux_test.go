//go:build linux

package unit

import (
	"io"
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
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	content := string(manager.systemdUnit())
	for _, required := range []string{
		"Type=exec",
		`ExecStart="` + executable + `" __daemon`,
		"Restart=on-failure",
		"KillMode=process",
		"TimeoutStopSec=30s",
		"UMask=0077",
	} {
		if !strings.Contains(content, required) {
			t.Errorf("systemd unit lacks %q:\n%s", required, content)
		}
	}
}
