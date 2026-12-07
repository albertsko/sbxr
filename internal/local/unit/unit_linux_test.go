//go:build linux

package unit

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

	manager, err := New(Options{Executable: testShellExecutable, Home: root})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := manager.Status(t.Context()); err == nil || !strings.Contains(err.Error(), "Failed to connect to bus") {
		t.Fatalf("manager failure = %v", err)
	}
}

func TestSystemdRunsInvocationAfterSymlinkSwap(t *testing.T) {
	t.Parallel()

	probe := exec.CommandContext(t.Context(), "systemctl", "--user", "show", "--property=Version")
	if output, err := probe.CombinedOutput(); err != nil {
		t.Skipf("native systemd execution requires an available user manager: %v: %s", err, output)
	}

	root := t.TempDir()
	invocation := filepath.Join(root, "sbxr tools${SBXR_EXPAND}")
	record := filepath.Join(root, "invocation.txt")
	first := filepath.Join(root, "first")

	second := filepath.Join(root, "second")
	source := filepath.Join(root, "record.go")

	const program = `package main
import ("os"; "strings")
func main() {
 path, err := os.Executable()
 if err != nil { panic(err) }
 data := path + "\n" + strings.Join(os.Args, "\n") + "\n"
 if err := os.WriteFile(os.Getenv("SBXR_RECORD"), []byte(data), 0600); err != nil { panic(err) }
}
`
	if err := os.WriteFile(source, []byte(program), 0o600); err != nil {
		t.Fatal(err)
	}

	build := exec.CommandContext(t.Context(), "go", "build", "-o", first, source)
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build native argv recorder: %v: %s", err, output)
	}

	binary, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(second, binary, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(first, invocation); err != nil {
		t.Fatal(err)
	}

	manager, err := New(
		Options{
			Executable:  invocation,
			Home:        root,
			Label:       "dev.sbxr.test." + strings.ToLower(rand.Text()),
			Environment: map[string]string{"SBXR_RECORD": record, "SBXR_EXPAND": "must-not-expand"},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 15*time.Second)
		defer cancel()

		if err := manager.Uninstall(ctx); err != nil {
			t.Error(err)
		}
	})

	if err := manager.prepareLog(); err != nil {
		t.Fatal(err)
	}

	if err := writeUnit(manager.Path(), manager.systemdUnit()); err != nil {
		t.Fatal(err)
	}

	if err := manager.systemctl(t.Context(), "link", manager.Path()); err != nil {
		t.Fatal(err)
	}

	if err := manager.systemctl(t.Context(), "daemon-reload"); err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{first, second} {
		if target == second {
			if err := os.Remove(invocation); err != nil {
				t.Fatal(err)
			}

			if err := os.Symlink(second, invocation); err != nil {
				t.Fatal(err)
			}
		}

		if err := manager.Start(t.Context()); err != nil {
			t.Fatal(err)
		}

		want := target + "\n" + invocation + "\n__daemon\n"
		deadline := time.Now().Add(5 * time.Second)

		for {
			data, err := os.ReadFile(record)
			if err == nil && string(data) == want {
				break
			}

			if time.Now().After(deadline) {
				t.Fatalf("native invocation = %q, %v; want %q", data, err, want)
			}

			time.Sleep(10 * time.Millisecond)
		}

		if err := manager.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSystemdUninstallLinkedAndGone(t *testing.T) {
	root := t.TempDir()

	manager, err := New(Options{Executable: testShellExecutable, Home: root, Label: "dev.sbxr.test.uninstall"})
	if err != nil {
		t.Fatal(err)
	}

	calls := filepath.Join(root, "calls")

	t.Setenv("SBXR_UNIT_FILE", manager.Path())
	t.Setenv("SBXR_STOPPED", filepath.Join(root, "stopped"))
	t.Setenv("SBXR_CALLS", calls)
	t.Setenv("SBXR_LOAD_STATE", "")
	t.Setenv("SBXR_DENY_SHOW", "0")
	t.Setenv("SBXR_DENY_STOP", "0")
	t.Setenv("SBXR_DENY_DISABLE", "0")
	t.Setenv("PATH", root)

	const control = `#!/bin/sh
printf '%s\n' "$2" >> "$SBXR_CALLS"
case "$2" in
 show)
  [ "$SBXR_DENY_SHOW" != 1 ] || exit 1
  state=not-found
  [ ! -f "$SBXR_UNIT_FILE" ] || state=loaded
  [ -z "$SBXR_LOAD_STATE" ] || state=$SBXR_LOAD_STATE
  printf 'LoadState=%s\nActiveState=inactive\nMainPID=0\n' "$state"
  ;;
 stop)
  [ -f "$SBXR_UNIT_FILE" ] || exit 1
  [ "$SBXR_DENY_STOP" != 1 ] || exit 1
  : > "$SBXR_STOPPED"
  ;;
 disable)
  [ "$SBXR_DENY_DISABLE" != 1 ] || exit 1
  [ "$3" != --now ] || exit 1
  if [ ! -f "$SBXR_UNIT_FILE" ]; then
   printf 'Failed to disable unit: Unit does not exist.\n' >&2
   exit 1
  fi
  [ -f "$SBXR_STOPPED" ] || exit 1
  ;;
 daemon-reload) ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(root, "systemctl"), []byte(control), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := writeUnit(manager.Path(), manager.systemdUnit()); err != nil {
		t.Fatal(err)
	}

	for _, deny := range []string{"SBXR_DENY_STOP", "SBXR_DENY_DISABLE"} {
		t.Setenv(deny, "1")

		if err := manager.Uninstall(t.Context()); err == nil {
			t.Fatalf("ignored %s while removal was required", deny)
		}

		if _, err := os.Stat(manager.Path()); err != nil {
			t.Fatalf("failed removal deleted unit: %v", err)
		}

		t.Setenv(deny, "0")
	}

	if err := os.WriteFile(calls, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := manager.Uninstall(t.Context()); err != nil {
		t.Fatal(err)
	}

	if data, err := os.ReadFile(calls); err != nil || string(data) != "show\nstop\ndisable\ndaemon-reload\n" {
		t.Fatalf("unexpected uninstall command order: %q, %v", data, err)
	}

	if err := os.WriteFile(calls, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := manager.Uninstall(t.Context()); err != nil {
		t.Fatalf("second uninstall: %v", err)
	}

	if data, err := os.ReadFile(calls); err != nil || string(data) != "show\n" {
		t.Fatalf("absent unit triggered native mutations: %q, %v", data, err)
	}

	for _, state := range []string{"loaded", "error"} {
		t.Setenv("SBXR_LOAD_STATE", state)

		if err := manager.Uninstall(t.Context()); err == nil {
			t.Fatalf("ignored removal failure for absent file with LoadState=%s", state)
		}
	}

	t.Setenv("SBXR_LOAD_STATE", "not-found")
	t.Setenv("SBXR_DENY_SHOW", "1")

	if err := manager.Uninstall(t.Context()); err == nil {
		t.Fatal("ignored native manager failure with absent file")
	}

	t.Setenv("SBXR_DENY_SHOW", "0")

	if err := os.Symlink(filepath.Join(root, "missing.service"), manager.Path()); err != nil {
		t.Fatal(err)
	}

	if err := manager.Uninstall(t.Context()); err == nil {
		t.Fatal("treated a dangling unit symlink as an absent file")
	}
}

func TestSystemdUninstallEnabledUnit(t *testing.T) {
	t.Parallel()

	probe := exec.CommandContext(t.Context(), "systemctl", "--user", "show", "--property=Version")
	if output, err := probe.CombinedOutput(); err != nil {
		t.Skipf("native systemd execution requires an available user manager: %v: %s", err, output)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	config := os.Getenv("XDG_CONFIG_HOME")
	if config == "" {
		config = filepath.Join(home, ".config")
	}

	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped-%t", stopped), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()

			executable := filepath.Join(root, "wait")
			if err := os.WriteFile(executable, []byte("#!/bin/sh\nexec /bin/sleep 120\n"), 0o700); err != nil {
				t.Fatal(err)
			}

			manager, err := New(
				Options{
					Executable: executable,
					Home:       root,
					ConfigHome: config,
					Label:      "dev.sbxr.test." + strings.ToLower(rand.Text()),
				},
			)
			if err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 15*time.Second)
				defer cancel()

				if err := manager.Uninstall(ctx); err != nil {
					t.Error(err)
				}
			})

			if err := manager.Install(t.Context()); err != nil {
				t.Fatal(err)
			}

			if stopped {
				if err := manager.Stop(t.Context()); err != nil {
					t.Fatal(err)
				}
			}

			for range 2 {
				if err := manager.Uninstall(t.Context()); err != nil {
					t.Fatal(err)
				}
			}

			state, err := manager.Status(t.Context())
			if err != nil || state.Installed || state.Loaded || state.Running {
				t.Fatalf("unit survives uninstall: %+v, %v", state, err)
			}

			link := filepath.Join(config, "systemd", "user", "default.target.wants", manager.systemdName())
			if _, err := os.Lstat(link); !os.IsNotExist(err) {
				t.Fatalf("enable link remains: %v", err)
			}
		})
	}
}
