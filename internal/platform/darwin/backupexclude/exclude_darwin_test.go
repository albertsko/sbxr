package backupexclude_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/platform/darwin/backupexclude"
)

func TestExcludeRealTimeMachine(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := backupexclude.Exclude(t.Context(), dir); err != nil {
		t.Fatal(err)
	}

	output, err := exec.CommandContext(
		t.Context(),
		"/usr/bin/tmutil",
		"isexcluded",
		dir,
	).Output()
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(strings.TrimSpace(string(output)), "[Excluded]") {
		t.Fatalf("tmutil isexcluded output = %q, want [Excluded]", output)
	}
}
