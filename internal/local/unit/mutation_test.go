package unit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStartSharesUnitLockAcrossStateRoots(t *testing.T) {
	t.Parallel()

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			t.Parallel()

			manager, err := New(Options{Executable: executable, Home: t.TempDir(), Label: "dev.sbxr.test.lock"})
			if err != nil {
				t.Fatal(err)
			}

			manager.goos = goos

			lock, err := manager.lockMutation(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()

			other := *manager
			other.stateHome = filepath.Join(t.TempDir(), "state")
			other.configHome = filepath.Join(t.TempDir(), "config")

			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()

			if err := other.Start(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("start bypassed reconciliation lock: %v", err)
			}

			other.label = "dev.sbxr.test.independent"

			independent, err := other.lockMutation(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			_ = independent.Close()
		})
	}
}
