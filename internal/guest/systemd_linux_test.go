package guest

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSystemdEntrypoint(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := profile{dir: dir, env: []string{"PATH=" + dir}, cred: nil}

	for _, name := range []string{"systemd", "busybox"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink("systemd", filepath.Join(dir, "init")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("busybox", filepath.Join(dir, "other-init")); err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]bool{
		"systemd": true, "init": true, "./init": true, "other-init": false, "missing": false,
	} {
		cmd := p.command(t.Context(), []string{name})
		if got := isSystemd(cmd); got != want {
			t.Errorf("isSystemd(%q) = %t, want %t", name, got, want)
		}
	}
}
