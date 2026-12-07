//nolint:paralleltest // These CLI tests change process environment.
package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/vmstore"
)

// envTestStore points the runtime directory at a temporary path under dir on both macOS and Linux.
func envTestStore(t *testing.T, dir string) vmstore.Store {
	t.Helper()

	t.Setenv("HOME", dir)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))

	store, err := commandStore()
	if err != nil {
		t.Fatal(err)
	}

	return store
}

func evalShell(t *testing.T, dir, line string) string {
	t.Helper()

	shell := exec.CommandContext(t.Context(), "/bin/sh", "-c", `eval "$1" && printf %s "$DOCKER_HOST"`, "sh", line)
	shell.Env = []string{"PATH=/usr/bin:/bin"}
	shell.Dir = dir

	output, err := shell.Output()
	if err != nil {
		t.Fatalf("evaluate %q: %v", line, err)
	}

	return string(output)
}

func TestEnvShellQuoting(t *testing.T) {
	//nolint:usetesting // macOS Unix socket paths must stay short.
	root, err := os.MkdirTemp("/tmp", "sx-env-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(root) })

	for _, test := range []struct {
		name, dir string
		quoted    bool
	}{
		{"safe", "plain", false},
		{"unsafe", "it's $(touch pwned) `touch pwned`;x y", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := filepath.Join(root, test.dir)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}

			store := envTestStore(t, dir)
			createTestVM(t, store)

			socketPath := filepath.Join(store.Run, "vms", daemonTestVM, "docker.sock")

			for _, running := range []bool{false, true} {
				if running {
					lock, err := store.Lock(daemonTestVM)
					if err != nil {
						t.Fatal(err)
					}

					t.Cleanup(func() { _ = lock.Close() })
				}

				var output bytes.Buffer
				if err := run([]string{envCommandName, daemonTestVM}, &output, io.Discard); err != nil {
					t.Fatal(err)
				}

				line, found := strings.CutSuffix(output.String(), "\n")
				if !found || strings.Contains(line, "\n") || !strings.HasPrefix(line, "export DOCKER_HOST=") {
					t.Fatalf("output = %q", output.String())
				}

				if test.quoted == (line == "export DOCKER_HOST=unix://"+socketPath) {
					t.Fatalf("running=%t quoting: %q", running, line)
				}

				shellEvaluatedDockerHost := evalShell(t, root, line)
				if shellEvaluatedDockerHost != "unix://"+socketPath {
					t.Fatalf(
						"running=%t DOCKER_HOST = %q, want unix://%s",
						running,
						shellEvaluatedDockerHost,
						socketPath,
					)
				}
			}

			if _, err := os.Lstat(filepath.Join(root, "pwned")); !os.IsNotExist(err) {
				t.Fatalf("shell output ran an injected command: %v", err)
			}

			if _, err := os.Lstat(store.Run); !os.IsNotExist(err) {
				t.Fatalf("env created runtime state, so it may have started a daemon or VM: %v", err)
			}
		})
	}
}

func TestShellQuote(t *testing.T) {
	t.Parallel()

	for value, want := range map[string]string{
		"unix:///tmp/a-b_c/d.sock": "unix:///tmp/a-b_c/d.sock",
		"unix:///tmp/a b":          "'unix:///tmp/a b'",
		"unix:///tmp/it's":         `'unix:///tmp/it'\''s'`,
		"''":                       `''\'''\'''`,
		"":                         "''",
	} {
		if got := shellQuote(value); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", value, got, want)
		}
	}
}

func TestEnvRejectsMissingVMAndLongSocket(t *testing.T) {
	//nolint:usetesting // macOS Unix socket paths must stay short.
	root, err := os.MkdirTemp("/tmp", "sx-env-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(root) })

	store := envTestStore(t, root)
	if err := run([]string{envCommandName, daemonTestVM}, io.Discard, io.Discard); err == nil {
		t.Fatal("accepted a missing VM")
	}

	createTestVM(t, store)

	long := filepath.Join(root, strings.Repeat("d", 100))
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", long)
	t.Setenv("XDG_RUNTIME_DIR", long)

	var output bytes.Buffer

	err = run([]string{envCommandName, daemonTestVM}, &output, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "including NUL") || output.Len() != 0 {
		t.Fatalf("long socket path: output=%q err=%v", output.String(), err)
	}
}

func TestEnvRejectsControlCharacters(t *testing.T) {
	//nolint:usetesting // macOS Unix socket paths must stay short.
	root, err := os.MkdirTemp("/tmp", "sx-env-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(root) })

	for _, name := range []string{"line\nbreak", "tab\there", "esc\x1b[0m"} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		store := envTestStore(t, dir)
		createTestVM(t, store)

		var output bytes.Buffer

		err := run([]string{envCommandName, daemonTestVM}, &output, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "control character") || output.Len() != 0 {
			t.Errorf("%q: output=%q err=%v", name, output.String(), err)
		}
	}
}
