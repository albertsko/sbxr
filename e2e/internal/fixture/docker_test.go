package fixture

import (
	"os/exec"
	"testing"
)

func TestDockerDisconnectAssertions(t *testing.T) {
	t.Parallel()
	// Include the executable's testdata assertions in the ordinary unit gate.
	command := exec.CommandContext(t.Context(), "go", "test", "-count=1", "./testdata/docker")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("Docker disconnect assertions: %v\n%s", err, output)
	}
}
