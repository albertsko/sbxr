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
	armed := filepath.Join(dir, ".stage5-arm-stop_persisted")

	if err := os.WriteFile(armed, []byte("not armed"), 0o600); err != nil {
		t.Fatal(err)
	}

	stage5TestBoundary(dir, "stop_persisted")

	if _, err := os.Stat(filepath.Join(dir, ".stage5-reached-stop_persisted")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid marker published a boundary: %v", err)
	}
}
