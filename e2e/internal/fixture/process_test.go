package fixture

import (
	"os/exec"
	"syscall"
	"testing"
)

func TestProcessSignalRejectsChangedIdentity(t *testing.T) {
	t.Parallel()

	command := exec.CommandContext(t.Context(), "sleep", "30")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })

	identity, err := readProcess(t.Context(), command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}

	stale := identity

	stale.Record += "changed"
	if err := stale.Signal(t.Context(), syscall.SIGKILL); err == nil {
		t.Fatal("stale identity was allowed to signal a live process")
	}

	if same, err := identity.Matches(t.Context()); err != nil || !same {
		t.Fatalf("stale signal affected original owned process: %v", err)
	}

	if err := identity.Signal(t.Context(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}

	_ = command.Wait()

	if same, err := identity.Matches(t.Context()); err != nil || same {
		t.Fatalf("exited process still matched: %v", err)
	}
}
