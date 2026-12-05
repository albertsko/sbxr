package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostsWriteThroughSymlinkPreservesLinkAndBackup(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	configDir := filepath.Join(root, "config")
	hostsDir := filepath.Join(configDir, "hosts")
	targetDir := filepath.Join(root, "dotfiles")

	mkdirPrivate(t, hostsDir)
	mkdirPrivate(t, targetDir)

	target := filepath.Join(targetDir, "dev.yaml")
	original := []byte("version: 1\n# keep\ncpus: 2\n")
	writePrivate(t, target, original)

	logical := filepath.Join(hostsDir, "dev.yaml")
	if err := os.Symlink(target, logical); err != nil {
		t.Fatal(err)
	}

	repository := NewHosts(configDir)

	document, err := repository.Load(t.Context(), "dev")
	if err != nil {
		t.Fatal(err)
	}

	document, err = EditHost(document, Edit{Path: cpuPath, Value: 4})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := repository.Write(t.Context(), "dev", document, false); err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(logical)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("logical config is no longer a symlink")
	}

	written, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(written), "cpus: 4") || !strings.Contains(string(written), "# keep") {
		t.Errorf("target = %q, want edited config with comment", written)
	}

	backup, err := os.ReadFile(target + ".bak")
	if err != nil {
		t.Fatal(err)
	}

	if string(backup) != string(original) {
		t.Errorf("backup = %q, want %q", backup, original)
	}
}

func TestHostsWriteDetectsConcurrentChange(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	configDir := filepath.Join(root, "config")
	hostsDir := filepath.Join(configDir, "hosts")
	mkdirPrivate(t, hostsDir)

	path := filepath.Join(hostsDir, "dev.yaml")
	writePrivate(t, path, []byte("version: 1\ncpus: 2\n"))

	repository := NewHosts(configDir)

	document, err := repository.Load(t.Context(), "dev")
	if err != nil {
		t.Fatal(err)
	}

	document, err = EditHost(document, Edit{Path: cpuPath, Value: 4})
	if err != nil {
		t.Fatal(err)
	}

	writePrivate(t, path, []byte("version: 1\ncpus: 3\n"))

	_, err = repository.Write(t.Context(), "dev", document, false)
	if !errors.Is(err, ErrConcurrentChange) {
		t.Fatalf("Write() error = %v, want ErrConcurrentChange", err)
	}
}

func TestHostsSerializeCooperatingWriters(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	configDir := filepath.Join(root, "config")
	hostsDir := filepath.Join(configDir, "hosts")
	mkdirPrivate(t, hostsDir)

	path := filepath.Join(hostsDir, "dev.yaml")
	writePrivate(t, path, []byte("version: 1\ncpus: 2\n"))

	repository := NewHosts(configDir)

	first, err := repository.Load(t.Context(), "dev")
	if err != nil {
		t.Fatal(err)
	}

	second, err := repository.Load(t.Context(), "dev")
	if err != nil {
		t.Fatal(err)
	}

	first, err = EditHost(first, Edit{Path: cpuPath, Value: 3})
	if err != nil {
		t.Fatal(err)
	}

	second, err = EditHost(second, Edit{Path: cpuPath, Value: 4})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := repository.Write(t.Context(), "dev", first, false); err != nil {
		t.Fatal(err)
	}

	if _, err := repository.Write(t.Context(), "dev", second, false); !errors.Is(err, ErrConcurrentChange) {
		t.Fatalf("second Write() error = %v, want ErrConcurrentChange", err)
	}
}

func TestHostsRejectUnsafePermissions(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	configDir := filepath.Join(root, "config")
	hostsDir := filepath.Join(configDir, "hosts")
	mkdirPrivate(t, hostsDir)

	path := filepath.Join(hostsDir, "dev.yaml")
	writePrivate(t, path, []byte("version: 1\n"))

	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}

	_, err := NewHosts(configDir).Load(t.Context(), "dev")
	if err == nil {
		t.Fatal("Load() succeeded, want unsafe-permission error")
	}

	if !strings.Contains(err.Error(), "chmod go-w") {
		t.Errorf("error = %q, want permission fix", err)
	}
}

func TestHostsRejectBackupSymlink(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	configDir := filepath.Join(root, "config")
	hostsDir := filepath.Join(configDir, "hosts")
	mkdirPrivate(t, hostsDir)

	path := filepath.Join(hostsDir, "dev.yaml")
	writePrivate(t, path, []byte("version: 1\ncpus: 2\n"))

	if err := os.Symlink(filepath.Join(root, "foreign"), path+".bak"); err != nil {
		t.Fatal(err)
	}

	repository := NewHosts(configDir)

	document, err := repository.Load(t.Context(), "dev")
	if err != nil {
		t.Fatal(err)
	}

	document, err = EditHost(document, Edit{Path: cpuPath, Value: 4})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := repository.Write(t.Context(), "dev", document, false); err == nil {
		t.Fatal("Write() succeeded, want unsafe-backup error")
	}
}

func TestHostsRejectUnsafeParent(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	configDir := filepath.Join(root, "config")
	hostsDir := filepath.Join(configDir, "hosts")
	mkdirPrivate(t, hostsDir)
	writePrivate(t, filepath.Join(hostsDir, "dev.yaml"), []byte("version: 1\n"))

	if err := os.Chmod(configDir, 0o777); err != nil {
		t.Fatal(err)
	}

	_, err := NewHosts(configDir).Load(t.Context(), "dev")
	if err == nil {
		t.Fatal("Load() succeeded, want unsafe-parent error")
	}

	if !strings.Contains(err.Error(), "unsafe mode") {
		t.Errorf("error = %q, want unsafe mode", err)
	}
}

func TestHostsDryRunDoesNotWrite(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	configDir := filepath.Join(root, "config")
	hostsDir := filepath.Join(configDir, "hosts")
	mkdirPrivate(t, hostsDir)
	path := filepath.Join(hostsDir, "dev.yaml")
	original := []byte("version: 1\ncpus: 2\n")
	writePrivate(t, path, original)

	repository := NewHosts(configDir)

	document, err := repository.Load(t.Context(), "dev")
	if err != nil {
		t.Fatal(err)
	}

	document, err = EditHost(document, Edit{Path: cpuPath, Value: 4})
	if err != nil {
		t.Fatal(err)
	}

	diff, err := repository.Write(t.Context(), "dev", document, true)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(diff, "+cpus: 4") {
		t.Errorf("diff = %q, want edited value", diff)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if string(data) != string(original) {
		t.Errorf("dry run wrote %q, want %q", data, original)
	}
}

func TestHostsWriteRevalidatesEditedNode(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	configDir := filepath.Join(root, "config")
	hostsDir := filepath.Join(configDir, "hosts")
	mkdirPrivate(t, hostsDir)

	path := filepath.Join(hostsDir, "dev.yaml")
	original := []byte("version: 1\ncpus: 2\n")
	writePrivate(t, path, original)

	repository := NewHosts(configDir)

	document, err := repository.Load(t.Context(), "dev")
	if err != nil {
		t.Fatal(err)
	}

	cpus, err := mappingValue(document.Node, "cpus")
	if err != nil {
		t.Fatal(err)
	}

	cpus.Value = "0"

	if _, err := repository.Write(t.Context(), "dev", document, false); err == nil {
		t.Fatal("Write() succeeded, want full validation error")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if string(data) != string(original) {
		t.Errorf("invalid write changed file to %q, want %q", data, original)
	}
}

func TestHostsWriteNewDocument(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	configDir := filepath.Join(root, "config")
	hostsDir := filepath.Join(configDir, "hosts")
	mkdirPrivate(t, hostsDir)
	path := filepath.Join(hostsDir, "dev.yaml")

	document, err := NewHostDocument(path, HostConfig{Version: CurrentVersion})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := NewHosts(configDir).Write(t.Context(), "dev", document, false); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("new config mode = %04o, want 0600", got)
	}
}

func TestPresetsRejectBuiltinCollision(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	presetDir := filepath.Join(root, "presets")
	mkdirPrivate(t, presetDir)
	writePrivate(t, filepath.Join(presetDir, "npm.yaml"), []byte("version: 1\negress:\n  allow: [example.com]\n"))

	_, err := NewPresets(root).Names(context.Background())
	if err == nil {
		t.Fatal("Names() succeeded, want collision error")
	}

	if !strings.Contains(err.Error(), "built-in preset") {
		t.Errorf("error = %q, want built-in collision", err)
	}
}

func TestValidateShareExclusions(t *testing.T) {
	t.Parallel()

	root := privateTestRoot(t)
	protected := filepath.Join(root, "config")
	mkdirPrivate(t, protected)

	err := ValidateShareExclusions([]Share{{Path: root, Mode: ShareReadOnly}}, protected)
	if err == nil {
		t.Fatal("ValidateShareExclusions() succeeded, want overlap error")
	}
}

func privateTestRoot(t *testing.T) string {
	t.Helper()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	//nolint:usetesting // t.TempDir may be below world-writable /tmp.
	root, err := os.MkdirTemp(
		home,
		".sbxr-config-test-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove config test root: %v", err)
		}
	})

	return root
}

func mkdirPrivate(t *testing.T, path string) {
	t.Helper()

	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func writePrivate(t *testing.T, path string, data []byte) {
	t.Helper()

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
}
