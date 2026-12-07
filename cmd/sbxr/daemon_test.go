package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/unit"
)

const (
	daemonInstallAction = "install"
	daemonStatusAction  = "status"
	daemonRunning       = "running"
	daemonMalformed     = "malformed"
	daemonStale         = "stale"
	daemonSubcommand    = "daemon"
	daemonUninstall     = "uninstall"
	daemonJSONFlag      = "--json"
)

//nolint:paralleltest // Subtests share HOME and the same Unix socket.
func TestDaemonCommands(t *testing.T) {
	//nolint:usetesting // Keep Unix socket paths below the macOS limit.
	home, err := os.MkdirTemp("/tmp", "sx-cli-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("XDG_RUNTIME_DIR", home)
	// A controlled native manager avoids requiring a user bus in Linux CI.
	if runtime.GOOS == "linux" {
		control := filepath.Join(home, "systemctl")
		if err := os.WriteFile(
			control,
			[]byte("#!/bin/sh\nprintf 'LoadState=not-found\\nActiveState=inactive\\nMainPID=0\\n'\n"),
			0o700,
		); err != nil {
			t.Fatal(err)
		}

		t.Setenv("PATH", home+":"+os.Getenv("PATH"))
	}

	for _, sub := range []string{daemonInstallAction, daemonUninstall, daemonStatusAction} {
		var stdout, stderr bytes.Buffer
		if err := run([]string{daemonSubcommand, sub, "-h"}, &stdout, &stderr); err != nil {
			t.Errorf("%s help: %v", sub, err)
		}
	}

	dirs, err := paths.Resolve()
	if err != nil {
		t.Fatal(err)
	}

	if err := paths.EnsureRuntime(dirs.Runtime); err != nil {
		t.Fatal(err)
	}

	socket := filepath.Join(dirs.Runtime, "daemon.sock")

	for _, mode := range []string{"missing", daemonRunning, daemonMalformed, daemonStale} {
		t.Run(mode, func(t *testing.T) {
			if mode != "missing" {
				listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
				if err != nil {
					t.Fatal(err)
				}

				if mode == daemonStale {
					listener.(*net.UnixListener).SetUnlinkOnClose(false)
					_ = listener.Close()

					t.Cleanup(func() { _ = os.Remove(socket) })
				} else {
					if err := os.Chmod(socket, 0o600); err != nil {
						t.Fatal(err)
					}

					server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.Method != http.MethodGet || r.URL.Path != "/v1/status" {
							t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						}

						if mode == daemonMalformed {
							_, _ = w.Write([]byte("invalid"))
							return
						}

						w.Header().Set("X-Sbxr-Version", "0.2.0")
						_, _ = w.Write([]byte("invalid inventory"))
					})}
					go func() { _ = server.Serve(listener) }()

					t.Cleanup(func() { _ = server.Close() })
				}
			}

			var stdout, stderr bytes.Buffer

			err := run([]string{daemonSubcommand, daemonStatusAction, daemonJSONFlag}, &stdout, &stderr)

			var record struct {
				Unit struct {
					Installed bool `json:"installed"`
				} `json:"unit"`
				Running       bool   `json:"daemon_running"`
				DaemonVersion string `json:"daemon_version"`
				CLIVersion    string `json:"cli_version"`
				Error         string `json:"error"`
			}
			if decodeErr := json.Unmarshal(stdout.Bytes(), &record); decodeErr != nil {
				t.Fatalf("status JSON: %v; output %q, command error %v", decodeErr, stdout.String(), err)
			}

			failure := mode == daemonMalformed || mode == daemonStale
			if (err != nil) != failure || (record.Error != "") != failure {
				t.Errorf("status error = %v, record = %+v", err, record)
			}

			if record.Running != (mode == daemonRunning) || record.CLIVersion != buildVersion() ||
				record.Unit.Installed {
				t.Errorf("status = %+v", record)
			}

			if mode == daemonRunning && record.DaemonVersion != "0.2.0" {
				t.Errorf("daemon version = %q", record.DaemonVersion)
			}
		})
	}

	var plain, diagnostics bytes.Buffer
	if err := run([]string{daemonSubcommand, daemonStatusAction}, &plain, &diagnostics); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"Installed: false\n", "Loaded: ", "Running: ", "PID: ", "Daemon running: false\n",
		"Daemon version: \n", "CLI version: " + buildVersion() + "\n",
	} {
		if !strings.Contains(plain.String(), want) {
			t.Errorf("plain status lacks %q: %s", want, plain.String())
		}
	}

	if diagnostics.Len() != 0 || strings.Contains(plain.String(), "\x1b") {
		t.Fatalf("unexpected diagnostics/color: %q, %q", diagnostics.String(), plain.String())
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	command := daemonControlCommand()
	command.SilenceUsage = true
	command.SilenceErrors = true

	var failed bytes.Buffer
	command.SetOut(&failed)
	command.SetErr(&diagnostics)
	command.SetArgs([]string{daemonStatusAction, daemonJSONFlag})
	err = executeCommand(ctx, command)

	var record daemonStatus
	if decodeErr := json.Unmarshal(failed.Bytes(), &record); decodeErr != nil {
		t.Fatalf("native failure JSON: %v: %s", decodeErr, failed.String())
	}

	if !errors.Is(err, context.Canceled) || !strings.Contains(record.Error, "inspect ") {
		t.Fatalf("native failure: error %v, record %+v", err, record)
	}

	if _, err := os.Stat(dirs.State); !os.IsNotExist(err) {
		t.Fatalf("status mutated state directory: %v", err)
	}
}

func TestDaemonCommandsInstall(t *testing.T) {
	t.Parallel()

	// Native launchd integration runs only on macOS.
	if runtime.GOOS != "darwin" {
		return
	}

	//nolint:usetesting // The status command needs a short Unix socket path.
	home, err := os.MkdirTemp("/tmp", "sx-install-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(home) })

	label := "dev.sbxr.test." + strings.ToLower(rand.Text())
	helper := filepath.Join(home, "cli-test")

	build := exec.CommandContext(t.Context(), "go", "test", "-c", "-o", helper,
		"-ldflags=-X github.com/albertsko/sbxr/internal/local/unit.defaultLabel="+label, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI fixture: %v: %s", err, output)
	}

	target := filepath.Join(home, "target")
	//nolint:gocritic // Quotes are intentional Unix filename bytes.
	invocation := filepath.Join(home, "invocation space'\"%$tools")

	if err := os.WriteFile(target, []byte("#!/bin/sh\nwhile :; do sleep 1; done\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(target, invocation); err != nil {
		t.Fatal(err)
	}

	manager, err := unit.New(unit.Options{Executable: invocation, Home: home, Label: label})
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

	environment := map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, "config"),
		"XDG_STATE_HOME": filepath.Join(home, "state"), "XDG_CACHE_HOME": filepath.Join(home, "cache"),
		"XDG_RUNTIME_DIR": filepath.Join(home, "run"),
	}

	preserved := filepath.Join(environment["XDG_STATE_HOME"], "sbxr", "vms", "kept", "vm.json")
	if err := os.MkdirAll(filepath.Dir(preserved), 0o700); err != nil {
		t.Fatal(err)
	}

	const savedDefinition = `{"credential":"unchanged"}`
	if err := os.WriteFile(preserved, []byte(savedDefinition), 0o600); err != nil {
		t.Fatal(err)
	}

	var installedPID int

	for index, action := range []string{daemonInstallAction, daemonInstallAction, daemonStatusAction, daemonUninstall} {
		if index == 1 {
			environment["XDG_CACHE_HOME"] += "/changed"
		}

		child := exec.CommandContext(t.Context(), helper, "-test.run=^TestDaemonInstallHelper$")

		child.Env = append(
			os.Environ(),
			"SBXR_TEST_UNIT_ACTION="+action,
			"SBXR_TEST_INVOCATION="+invocation,
			"SECRET_TOKEN=do-not-persist",
		)
		for name, value := range environment {
			child.Env = append(child.Env, name+"="+value)
		}

		output, err := child.CombinedOutput()
		if err != nil {
			t.Fatalf("daemon %s: %v: %s", action, err, output)
		}

		if data, err := os.ReadFile(preserved); err != nil || string(data) != savedDefinition {
			t.Fatalf("%s changed VM definition: %q, %v", action, data, err)
		}

		if index == 1 && !strings.Contains(string(output), "sbxr daemon uninstall && sbxr daemon install") {
			t.Fatalf("missing actionable reload notice: %s", output)
		}

		if action == daemonStatusAction {
			var record daemonStatus
			if err := json.Unmarshal(bytes.SplitN(output, []byte("\n"), 2)[0], &record); err != nil {
				t.Fatalf("installed status: %v: %s", err, output)
			}

			if !record.Unit.Installed || !record.Unit.Loaded || !record.Unit.Running || record.Unit.PID <= 0 ||
				record.DaemonRunning ||
				record.Error != "" {
				t.Fatalf("installed native status = %+v", record)
			}

			continue
		}

		if action == daemonUninstall {
			if _, err := os.Stat(manager.Path()); !os.IsNotExist(err) {
				t.Fatalf("unit remains: %v", err)
			}

			continue
		}

		deadline := time.Now().Add(5 * time.Second)

		for {
			status, err := manager.Status(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if status.Running {
				if installedPID != 0 && status.PID != installedPID {
					t.Fatalf("reinstall changed PID from %d to %d", installedPID, status.PID)
				}

				installedPID = status.PID

				break
			}

			if time.Now().After(deadline) {
				t.Fatal("installed native unit did not start")
			}

			time.Sleep(10 * time.Millisecond)
		}

		data, err := exec.CommandContext(t.Context(), "/usr/bin/plutil", "-convert", "json", "-o", "-", manager.Path()).
			Output()
		if err != nil {
			t.Fatal(err)
		}

		var config struct {
			ProgramArguments     []string
			EnvironmentVariables map[string]string
			RunAtLoad            bool
			KeepAlive            map[string]bool
			AbandonProcessGroup  bool
			ExitTimeOut          int
		}
		if err := json.Unmarshal(data, &config); err != nil {
			t.Fatal(err)
		}

		if len(config.ProgramArguments) != 2 || config.ProgramArguments[0] != invocation ||
			config.ProgramArguments[1] != "__daemon" {
			t.Fatalf("installed invocation = %v", config.ProgramArguments)
		}

		if successful, ok := config.KeepAlive["SuccessfulExit"]; !ok || successful {
			t.Fatalf("missing or incorrect KeepAlive.SuccessfulExit: %v", config.KeepAlive)
		}

		if !config.RunAtLoad || config.KeepAlive["SuccessfulExit"] || !config.AbandonProcessGroup ||
			config.ExitTimeOut != 30 {
			t.Fatalf("lifetime settings = %+v", config)
		}

		if len(config.EnvironmentVariables) != len(environment) {
			t.Fatalf("installed environment = %v", config.EnvironmentVariables)
		}

		for name, value := range environment {
			if config.EnvironmentVariables[name] != value {
				t.Errorf("environment %s = %q, want %q", name, config.EnvironmentVariables[name], value)
			}
		}

		if strings.Contains(manager.Path(), "LaunchDaemon") {
			t.Fatalf("installed system service: %s", manager.Path())
		}
	}
}

func TestDaemonInstallHelper(t *testing.T) {
	t.Parallel()

	action := os.Getenv("SBXR_TEST_UNIT_ACTION")
	if action == "" {
		return
	}

	os.Args = []string{os.Getenv("SBXR_TEST_INVOCATION"), daemonSubcommand, action}
	if action == daemonStatusAction {
		os.Args = append(os.Args, daemonJSONFlag)
	}

	main()
}
