package vm_test

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmrun"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
)

func TestExecExitCode(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.WorkloadImage(t)
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "exec-test", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "exec-test")
	host.MustRun(t, "vm", "start", "exec-test")
	output, err := host.Command(t, "vm", "exec", "exec-test", "--", "/workload", "exit42")

	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 42 {
		t.Fatalf("exec exit: %v, output: %s", err, output)
	}
}

func TestExecAfterWorkloadExit(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.WorkloadImage(t, "exit42")
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "repair", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "repair")
	host.MustRun(t, "vm", "start", "repair")
	waitList(t, host, `"exit_code":42`)
	output, err := host.Command(t, "vm", "exec", "repair", "--", "/workload", "exit42")

	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 42 {
		t.Fatalf("repair exec exit: %v, output: %s", err, output)
	}

	waitList(t, host, `"exit_code":42`)
}

func TestExecDisconnectKillsGroup(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.ConfiguredWorkloadImage(t, func(config *v1.Config) { config.User = "0" })
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "disconnect", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "disconnect")
	host.MustRun(t, "vm", "start", "disconnect")
	command := exec.CommandContext(t.Context(), host.Binary, "vm", "exec", "disconnect", "--", "/workload", "stubborn")
	command.Env = host.Env
	command.Stdin = strings.NewReader(strings.Repeat("x", 1<<20))

	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()

	scanner := bufio.NewScanner(output)
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), "CHILD READY") {
			break
		}
	}

	if scanner.Err() != nil {
		t.Fatal(scanner.Err())
	}

	host.MustRun(t, "vm", "exec", "disconnect", "--", "/workload", "check-live-child")

	_ = command.Process.Kill()
	_ = command.Wait()

	time.Sleep(6 * time.Second)

	outputText, err := host.Command(t, "vm", "exec", "disconnect", "--", "/workload", "check-child")
	if err != nil || !strings.Contains(outputText, "CHILD GONE") {
		log, _ := os.ReadFile(filepath.Join(host.State, "vms", "disconnect", "console.log"))
		t.Logf("console: %s", log)
		t.Fatalf("disconnect group: %v %s", err, outputText)
	}
}

func TestShelllessImageDiagnostic(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.WorkloadImage(t)
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "shellless", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "shellless")
	host.MustRun(t, "vm", "start", "shellless")

	output, err := host.Command(t, "vm", "shell", "shellless")
	if err == nil || !strings.Contains(output, "sbxr vm exec shellless -- CMD [ARG...]") {
		t.Fatalf("shellless: %v %s", err, output)
	}
}

//nolint:paralleltest // Sequential execs exercise fresh terminals in one VM without overlapping sessions.
func TestExecPTYResize(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.WorkloadImage(t)
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "tty", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "tty")
	host.MustRun(t, "vm", "start", "tty")

	for attempt := range 8 {
		t.Run(fmt.Sprintf("exec-%d", attempt), func(t *testing.T) {
			conn, err := vmrun.Exec(
				t.Context(),
				vmstore.Store{State: host.State, Run: vmRuntime(host), Cache: ""},
				"tty",
				proto.ExecRequest{Argv: []string{"/workload", "tty"}, TTY: true, Rows: 24, Cols: 80, Shell: false},
			)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

			var output string
			for !strings.Contains(output, "SIZE 24 80") {
				frame, err := proto.ReadExecFrame(conn)
				if err != nil || frame.Type == 6 {
					t.Fatalf("initial tty: %v %s", err, output)
				}

				output += string(frame.Data)
			}

			if err := proto.WriteExecFrame(conn, proto.ExecFrame{Type: 5, Data: []byte{0, 40, 0, 100}}); err != nil {
				t.Fatal(err)
			}

			for !strings.Contains(output, "RESIZED") {
				frame, err := proto.ReadExecFrame(conn)
				if err != nil || frame.Type == 6 {
					t.Fatalf("resize tty: %v %s", err, output)
				}

				output += string(frame.Data)
			}
		})
	}
}

func TestExecCLIUsesTerminal(t *testing.T) {
	t.Parallel()

	host := fixture.NewVM(t)
	if runtime.GOOS != "darwin" {
		t.Skip("macOS script terminal driver")
	}

	ref, closeRegistry := fixture.WorkloadImage(t)
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "terminal", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "terminal")
	host.MustRun(t, "vm", "start", "terminal")
	command := exec.CommandContext(
		t.Context(),
		"script",
		"-q",
		"/dev/null",
		host.Binary,
		"vm",
		"exec",
		"terminal",
		"--",
		"/workload",
		"tty-only",
	)
	command.Env = host.Env

	output, err := command.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "SIZE ") || strings.Contains(string(output), "TTY ERROR") {
		t.Fatalf("CLI terminal: %v %s", err, output)
	}
}

func TestConcurrentRepairExec(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.WorkloadImage(t, "exit42")
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "concurrent", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "concurrent")
	host.MustRun(t, "vm", "start", "concurrent")
	waitList(t, host, `"exit_code":42`)

	results := make(chan error, 8)

	for range 8 {
		go func() {
			_, err := host.Command(t, "vm", "exec", "concurrent", "--", "/workload", "exit42")
			results <- err
		}()
	}

	for range 8 {
		var exited *exec.ExitError
		if err := <-results; !errors.As(err, &exited) || exited.ExitCode() != 42 {
			t.Fatalf("concurrent repair: %v", err)
		}
	}

	waitList(t, host, `"exit_code":42`)
}

func TestStopActiveRepair(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.ConfiguredWorkloadImage(
		t,
		func(config *v1.Config) { config.Entrypoint = nil; config.Cmd = nil },
	)
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "active-repair", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "active-repair")
	host.MustRun(t, "vm", "start", "active-repair")
	command := exec.CommandContext(
		t.Context(),
		host.Binary,
		"vm",
		"exec",
		"active-repair",
		"--",
		"/workload",
		"stubborn",
	)
	command.Env = host.Env

	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()

	scanner := bufio.NewScanner(output)
	ready := false

	for scanner.Scan() {
		if strings.Contains(scanner.Text(), "CHILD READY") {
			ready = true
			break
		}
	}

	if !ready {
		t.Fatalf("repair did not start: %v", scanner.Err())
	}

	host.MustRun(t, "vm", "stop", "active-repair")

	finished := make(chan error, 1)
	go func() { finished <- command.Wait() }()

	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("exec survived VM stop")
	}

	waitList(t, host, `"state":"stopped"`)
}

func TestShellFallsBackForConfiguredUser(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, closeRegistry := fixture.ShellFallbackImage(t)
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "shell-access", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "shell-access")
	host.MustRun(t, "vm", "start", "shell-access")
	command := exec.CommandContext(t.Context(), host.Binary, "vm", "shell", "shell-access")
	command.Env = host.Env
	command.Stdin = strings.NewReader("id -u; echo SHELL FALLBACK; exit 0\n")

	output, err := command.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "123") || !strings.Contains(string(output), "SHELL FALLBACK") {
		t.Fatalf("shell fallback: %v %s", err, output)
	}
}

func TestExecCgroupOwnership(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, shutdown := fixture.ExecCgroupImage(t)
	defer shutdown()

	host.MustRun(t, "vm", "create", "exec-cgroup", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "exec-cgroup")
	host.MustRun(t, "vm", "start", "exec-cgroup")
	host.MustRun(
		t,
		"vm",
		"exec",
		"exec-cgroup",
		"--",
		"/exec.test",
		"-test.v",
		"-test.run=^TestExecCgroup(AbortTreeAndSweep|NaturalExitSweep)$",
		"-test.timeout=30s",
	)
}

func TestExecAfterNestedCgroups(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, shutdown := fixture.ConfiguredWorkloadImage(t, func(config *v1.Config) { config.User = "0" })
	defer shutdown()

	host.MustRun(t, "vm", "create", "nested-exec", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "nested-exec")
	host.MustRun(t, "vm", "start", "nested-exec")
	host.MustRun(t, "vm", "exec", "nested-exec", "--", "/workload", "nested-cgroup")
	host.MustRun(t, "vm", "exec", "nested-exec", "--", "/workload", "process")
}
