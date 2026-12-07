package vm_test

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

const (
	distrolessKind  = "distroless"
	oneShotKind     = "oneshot"
	missingKind     = "missing"
	invalidUserKind = "invalid-user"
	invalidCWDKind  = "invalid-cwd"
)

//nolint:paralleltest // Matrix cases share one isolated VM store and run sequentially.
func TestWorkloadExecMatrix(t *testing.T) {
	t.Parallel()

	host := fixture.NewVM(t)

	kinds := []string{"scratch", distrolessKind, oneShotKind, "empty", missingKind, invalidUserKind, invalidCWDKind}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			ref, closeRegistry := fixture.ConfiguredWorkloadImage(t, func(config *v1.Config) {
				switch kind {
				case "scratch":
					config.User = "0:0"
				case distrolessKind:
					config.Env = []string{"TASK8_ENV=kept"}
					config.WorkingDir = "/etc"
				case oneShotKind:
					config.Cmd = []string{"exit42"}
				case "empty":
					config.Entrypoint = nil
					config.Cmd = nil
				case missingKind:
					config.Entrypoint = []string{"/missing"}
				case invalidUserKind:
					config.User = "missing-user"
				case invalidCWDKind:
					config.WorkingDir = "/missing-directory"
				}
			})
			defer closeRegistry()

			host.MustRun(t, "vm", "create", kind, "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
			host.StopOnCleanup(t, kind)
			output, err := host.Command(t, "vm", "start", kind)

			failed := kind == missingKind || kind == invalidUserKind || kind == invalidCWDKind
			if (err != nil) != failed {
				t.Fatalf("start: %v %s", err, output)
			}

			if kind == oneShotKind {
				waitList(t, host, `"exit_code":42`)
			}

			command := exec.CommandContext(
				t.Context(),
				host.Binary,
				"vm",
				"exec",
				kind,
				"--",
				"/workload",
				"echo",
				"a b",
				"",
				"--flag",
			)
			command.Env = host.Env
			command.Stdin = strings.NewReader("abc")

			var stdout, stderr bytes.Buffer

			command.Stdout = &stdout
			command.Stderr = &stderr

			err = command.Run()
			if kind == invalidUserKind || kind == invalidCWDKind {
				if err == nil || !strings.Contains(stderr.String(), missingKind) {
					t.Fatalf("repair configuration: %v %s", err, &stderr)
				}

				return
			}

			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 7 ||
				stdout.String() != "ARGS [\"a b\" \"\" \"--flag\"]\nabc" ||
				stderr.String() != "done" {
				t.Fatalf("argv/EOF: %v stdout=%q stderr=%q", err, &stdout, &stderr)
			}

			if kind == distrolessKind {
				output := host.MustRun(t, "vm", "exec", kind, "--", "/workload", "process")
				if output != "kept|123|456|/etc" {
					t.Fatalf("exec process config: %q", output)
				}
			}

			output, err = host.Command(t, "vm", "exec", kind, "--", "/workload", "signal")
			if !errors.As(err, &exited) || exited.ExitCode() != 143 {
				t.Fatalf("signal: %v %s", err, output)
			}
		})
	}
}

func TestAlpineCmdAndShell(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.UpstreamImage(t, "SBXR_E2E_ALPINE", func(config *v1.Config) {
		config.Entrypoint = nil
		config.Cmd = []string{
			"/bin/sh",
			"-c",
			"trap 'echo CUSTOM STOP; exit 0' USR1; echo CUSTOM READY; while :; do sleep 0.1; done",
		}
		config.StopSignal = "SIGUSR1"
	})
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "alpine", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "alpine")
	host.MustRun(t, "vm", "start", "alpine")
	waitConsole(t, host, "alpine", "CUSTOM READY")

	output := host.MustRun(
		t,
		"vm",
		"exec",
		"alpine",
		"--",
		"/bin/sh",
		"-c",
		"printf '%s|' \"$(hostname)\"; cat /etc/hostname",
	)
	if output != "alpine|alpine\n" {
		t.Fatalf("hostname: %q", output)
	}

	command := exec.CommandContext(t.Context(), host.Binary, "vm", "shell", "alpine")
	command.Env = host.Env
	command.Stdin = strings.NewReader("printf 'shell-ok'; exit\n")

	result, err := command.CombinedOutput()
	if err != nil || string(result) != "shell-ok" {
		t.Fatalf("shell: %v %s", err, result)
	}

	host.MustRun(t, "vm", "stop", "alpine")

	if output := readConsole(t, host, "alpine"); !strings.Contains(output, "CUSTOM STOP") {
		t.Fatalf("custom stop signal: %s", output)
	}
}

func TestSystemdWorkload(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.UpstreamImage(
		t,
		"SBXR_E2E_SYSTEMD",
		func(config *v1.Config) { config.Entrypoint = []string{"/sbin/init"}; config.Cmd = nil },
	)
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "systemd", "--image", ref, "--disk-gib", "2", "--memory-mib", "512")
	host.StopOnCleanup(t, "systemd")
	host.MustRun(t, "vm", "start", "systemd")

	deadline := time.Now().Add(10 * time.Second)

	for {
		output, err := host.Command(t, "vm", "exec", "systemd", "--", "/bin/test", "-S", "/run/systemd/private")
		if err == nil {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("systemd readiness: %v %s console=%s", err, output, readConsole(t, host, "systemd"))
		}

		time.Sleep(50 * time.Millisecond)
	}

	output := host.MustRun(
		t,
		"vm",
		"exec",
		"systemd",
		"--",
		"/bin/sh",
		"-c",
		"test \"$(cat /proc/1/comm)\" = systemd && systemctl start dbus && "+
			"systemd-run --quiet --wait --pipe /bin/echo delegated",
	)
	if !strings.Contains(output, "delegated") {
		t.Fatalf("systemd cgroup delegation: %s", output)
	}

	host.MustRun(t, "vm", "stop", "systemd")
}
