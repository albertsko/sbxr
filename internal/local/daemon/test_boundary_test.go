package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCrashBarrierIgnoresInvalidMarker(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	armed := filepath.Join(dir, ".boundary-arm-stop_persisted")

	if err := os.WriteFile(armed, []byte("not armed"), 0o600); err != nil {
		t.Fatal(err)
	}

	testBoundary(dir, "stop_persisted")

	if _, err := os.Stat(filepath.Join(dir, ".boundary-reached-stop_persisted")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid marker published a boundary: %v", err)
	}
}
