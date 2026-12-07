package fixture

import (
	"os/exec"
	"testing"
)

func TestWorkloadRouteAssertions(t *testing.T) {
	t.Parallel()
	// Include the executable's testdata assertions in the ordinary unit gate.
	command := exec.CommandContext(t.Context(), "go", "test", "-count=1", "./testdata/workload")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("workload route assertions: %v\n%s", err, output)
	}
}
