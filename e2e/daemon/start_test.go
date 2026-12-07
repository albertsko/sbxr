package daemon_test

import (
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
)

func TestDaemonStart(t *testing.T) {
	t.Parallel()
	host := fixture.NewVMWithoutDaemon(t)

	ref, shutdown := fixture.WorkloadImage(t)
	defer shutdown()

	host.MustRun(t, "vm", "create", "example", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")

	output, err := host.Command(t, "vm", "start", "example")
	if err == nil || !strings.Contains(output, "sbxr daemon install") {
		t.Fatalf("start without daemon: %v %s", err, output)
	}

	process := fixture.StartDaemon(t, host)
	host.StopOnCleanup(t, "example")
	host.MustRun(t, "vm", "start", "example")

	if process == nil {
		t.Fatal("private daemon did not start")
	}

	if err := process.Kill(); err != nil {
		t.Fatal(err)
	}

	output, err = host.Command(t, "vm", "exec", "example", "--", "/workload", "exit42")

	exited, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exited.ExitCode() != 42 {
		t.Fatalf("direct exec after daemon kill: %v %s", err, output)
	}

	if output := host.MustRun(t, "vm", "ls", "--json"); !strings.Contains(output, `"state":"running"`) {
		t.Fatalf("direct list: %s", output)
	}

	host.MustRun(t, "vm", "stop", "example")
	host.MustRun(t, "vm", "stop", "example")
}
