package unit

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testShellExecutable = "/bin/sh"
	testOldExecutable   = "old"
	testNewExecutable   = "new"
)

func TestUnitKeepsInvocationSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := filepath.Join(root, testOldExecutable)
	replacement := filepath.Join(root, testNewExecutable)
	//nolint:gocritic // Quotes and expansion characters are intentional Unix filename bytes.
	link := filepath.Join(root, "sbxr space'\"%$tools")

	for path, output := range map[string]string{target: testOldExecutable, replacement: testNewExecutable} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '"+output+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	manager, err := New(Options{Executable: link, Home: root})
	if err != nil {
		t.Fatal(err)
	}

	if manager.executable != link {
		t.Errorf("installed executable = %q, want %q", manager.executable, link)
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(replacement, link); err != nil {
		t.Fatal(err)
	}

	output, err := exec.CommandContext(t.Context(), manager.executable).Output()
	if err != nil {
		t.Fatal(err)
	}

	if string(output) != testNewExecutable {
		t.Fatalf("after symlink swap = %q, want new", output)
	}
}

func TestExecutablePath(t *testing.T) {
	root := t.TempDir()
	name := "sbxr space'\"%$tools"

	executable := filepath.Join(root, name)
	if err := os.Symlink(testShellExecutable, executable); err != nil {
		t.Fatal(err)
	}

	t.Chdir(root)
	t.Setenv("PATH", root)

	for _, input := range []string{executable, "./" + name, name} {
		got, err := ExecutablePath(input)
		if err != nil || got != executable {
			t.Errorf("ExecutablePath(%q) = %q, %v; want %q", input, got, err, executable)
		}
	}

	plain := filepath.Join(root, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	broken := filepath.Join(root, "broken")
	if err := os.Symlink("missing", broken); err != nil {
		t.Fatal(err)
	}

	for _, input := range []string{"", "missing", root, plain, broken} {
		if got, err := ExecutablePath(input); err == nil {
			t.Errorf("ExecutablePath(%q) = %q, want error", input, got)
		}
	}

	for _, input := range []string{root, plain, broken} {
		if _, err := New(Options{Executable: input, Home: root}); err == nil {
			t.Errorf("New(%q) accepted invalid executable", input)
		}
	}
}

//nolint:paralleltest // The ldflags-overridable default label is process-global.
func TestDisposableDefaultSystemdName(t *testing.T) {
	previous := defaultLabel
	defaultLabel = "dev.sbxr.disposable"

	t.Cleanup(func() { defaultLabel = previous })

	manager, err := New(Options{Executable: testShellExecutable, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	if got := manager.systemdName(); got != "dev.sbxr.disposable.service" {
		t.Fatalf("name = %q", got)
	}
}

func TestSystemdExecutableValidation(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/tmp/plain", "/tmp/with space", "/tmp/with$dollar", "/tmp/with%percent"} {
		if err := validateSystemdExecutable(path); err != nil {
			t.Errorf("valid executable %q: %v", path, err)
		}
	}

	for _, path := range []string{
		"/tmp/with'quote", "/tmp/with\"quote", `/tmp/with\backslash`, "/tmp/with\nnewline",
		"/tmp/with\ttab", "/tmp/with\x7fdelete",
	} {
		err := validateSystemdExecutable(path)
		if err == nil || !strings.Contains(err.Error(), "plain path") {
			t.Errorf("invalid systemd executable %q: %v", path, err)
		}
	}
}

func TestExecutablePathUsesOwnerPermissions(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("owner permission-class test requires a non-root user")
	}

	path := filepath.Join(t.TempDir(), "owner-no-execute")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o601); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, 0o601); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o601 {
		t.Fatalf("owner fixture mode must be 0601: %v, %v", info, err)
	}

	if _, err := ExecutablePath(path); err == nil {
		t.Fatal("accepted owner mode 0601 without owner execute permission")
	}
}
