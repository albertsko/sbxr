package fixture

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRequiredHardwareFailsClosed(t *testing.T) {
	if os.Getenv("SBXR_TEST_PROBE") == "1" {
		NewVM(t)
		return
	}

	t.Parallel()

	if runtime.GOOS != "darwin" {
		t.Skip("HVF probe subprocess fixtures require macOS")
	}

	for _, tc := range []struct{ name, script, want string }{
		{"command error", "exit 1", "probe HVF"},
		{"no hardware", "printf 0", "HVF unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if err := os.WriteFile(
				filepath.Join(dir, "sysctl"),
				[]byte("#!/bin/sh\n"+tc.script+"\n"),
				0o700,
			); err != nil {
				t.Fatal(err)
			}

			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}

			command := exec.CommandContext(t.Context(), executable, "-test.run=^TestRequiredHardwareFailsClosed$")
			command.Env = []string{"PATH=" + dir, "SBXR_E2E=1", "SBXR_TEST_PROBE=1"}

			output, err := command.CombinedOutput()
			if err == nil || !strings.Contains(string(output), tc.want) {
				t.Fatalf("required probe returned %v: %s", err, output)
			}
		})
	}
}
