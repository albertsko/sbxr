package fixture

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

// ArchiveCommand gives logical disk transfers a bounded five-minute lifetime.
func ArchiveCommand(t *testing.T, host VM, args ...string) (string, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()

	// #nosec G204 -- The executable and arguments come from the isolated test fixture.
	command := exec.CommandContext(ctx, host.Binary, args...)
	command.Env = host.Env
	output, err := command.CombinedOutput()

	return string(output), err
}
