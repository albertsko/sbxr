//go:build sbxr_e2e

package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSpawnLedgerRecordsEveryStart(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, ".stage5-spawns")
	stage5TestSpawn(dir, 1)

	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	stage5TestSpawn(dir, 5)
	stage5TestSpawn(dir, 8)

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if string(got) != "5\n8\n" {
		t.Fatalf("spawn ledger = %q", got)
	}
}
