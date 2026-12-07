package state

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestAtomicWriteReportsRenameStage(t *testing.T) {
	t.Parallel()

	for _, same := range []bool{false, true} {
		t.Run(map[bool]string{false: "changed bytes", true: "identical bytes"}[same], func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "state")

			before := []byte("old")
			if same {
				before = []byte("requested")
			}

			if err := os.WriteFile(path, before, 0o600); err != nil {
				t.Fatal(err)
			}

			err := atomicWrite(path, []byte("requested"), func(string) error { return syscall.EIO })
			if !errors.Is(err, ErrDurability) || !errors.Is(err, syscall.EIO) {
				t.Fatalf("post-rename sync failure lost stage or cause: %v", err)
			}

			data, err := os.ReadFile(path)
			if err != nil || string(data) != "requested" {
				t.Fatalf("replacement not visible: %q, %v", data, err)
			}
		})
	}
}
