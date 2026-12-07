package vm_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
)

func TestDefaultImageCannotSkipCandidate(t *testing.T) {
	t.Parallel()

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), binary, "-test.run=^TestDefaultImageCandidate$")
	command.Env = append(os.Environ(), "SBXR_E2E_DEFAULT_IMAGE=invalid-candidate", "SBXR_E2E=0", "PATH="+t.TempDir())
	command.Dir = filepath.Join(t.TempDir(), "e2e", "vm")

	if err := os.MkdirAll(command.Dir, 0o700); err != nil {
		t.Fatal(err)
	}

	output, err := command.CombinedOutput()
	if err == nil || (!strings.Contains(string(output), "probe HVF:") &&
		!strings.Contains(string(output), "KVM unavailable for required accelerated test:") &&
		!strings.Contains(string(output), "missing build payload")) {
		t.Fatalf("candidate must require acceleration instead of skipping: %v\n%s", err, output)
	}
}

func TestDefaultImageCandidate(t *testing.T) {
	ref := os.Getenv("SBXR_E2E_DEFAULT_IMAGE")
	if ref == "" {
		t.Skip("set SBXR_E2E_DEFAULT_IMAGE to verify a default image candidate")
	}

	t.Setenv("SBXR_E2E", "1") // An explicit candidate must never skip accelerated verification.
	host := fixture.NewVM(t)
	host.MustRun(t, "vm", "create", "candidate", "--image", ref, "--disk-gib", "4", "--memory-mib", "1024")
	host.StopOnCleanup(t, "candidate")
	host.MustRun(t, "vm", "start", "candidate")

	output := host.MustRun(t, "vm", "exec", "candidate", "--", "sh", "-ec", "printf candidate-booted")
	if output != "candidate-booted" {
		t.Fatalf("candidate did not execute in the guest: %q", output)
	}
}
