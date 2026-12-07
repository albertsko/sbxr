package vmstore

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/vm"
)

func TestArchiveConfigSizeRoundTrip(t *testing.T) {
	t.Parallel()

	for _, newline := range []bool{true, false} {
		t.Run(map[bool]string{true: "with-newline", false: "without-newline"}[newline], func(t *testing.T) {
			t.Parallel()
			s := importStore(t)
			config := importConfig()
			config.Credentials = []vm.Credential{}

			data, err := json.Marshal(config)
			if err != nil {
				t.Fatal(err)
			}

			padding := archiveConfigLimit - len(data)
			if newline {
				padding--
			}

			config.Image.Ref += strings.Repeat("a", padding)
			if err := s.Create("source", config, func(string, *os.File) error { return nil }); err != nil {
				t.Fatal(err)
			}

			path := filepath.Join(s.State, "vms", "source", archiveConfigName)

			data, err = os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			if !newline {
				data = data[:len(data)-1]
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			if len(data) != archiveConfigLimit {
				t.Fatalf("source config size: got %d, want %d", len(data), archiveConfigLimit)
			}

			archive := filepath.Join(t.TempDir(), "source.zst")
			if err := s.Export(t.Context(), "source", archive); err != nil {
				t.Fatal(err)
			}

			result, err := s.Import(t.Context(), archive, "restored")
			if !newline {
				if err == nil || !strings.Contains(err.Error(), "archive config exceeds 1 MiB") || result.Published {
					t.Fatalf("oversized sanitized config: result=%+v, err=%v", result, err)
				}

				if _, err := os.Stat(filepath.Join(s.State, "vms", "restored")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("oversized config published: %v", err)
				}

				return
			}

			if err != nil || !result.Published {
				t.Fatalf("import: result=%+v, err=%v", result, err)
			}

			data, err = os.ReadFile(filepath.Join(s.State, "vms", "restored", archiveConfigName))
			if err != nil {
				t.Fatal(err)
			}

			if len(data) != archiveConfigLimit {
				t.Fatalf("sanitized config size: got %d, want %d", len(data), archiveConfigLimit)
			}

			restored, err := s.Read("restored")
			if err != nil || restored.Autostart || len(restored.Credentials) != 0 {
				t.Fatalf("sanitized config: %+v, %v", restored, err)
			}

			if err := s.Export(t.Context(), "restored", filepath.Join(t.TempDir(), "restored.zst")); err != nil {
				t.Fatalf("re-export: %v", err)
			}
		})
	}
}

func TestExportRejectsEmptyBasenameBeforeLock(t *testing.T) {
	t.Parallel()

	for _, filename := range []string{"", t.TempDir() + string(filepath.Separator)} {
		t.Run(filename, func(t *testing.T) {
			t.Parallel()
			s := importStore(t)

			if err := s.Export(t.Context(), "source", filename); err == nil ||
				!strings.Contains(err.Error(), "export destination must have a filename") {
				t.Fatalf("empty basename: %v", err)
			}

			if _, err := os.Stat(s.State); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("export touched VM state before rejecting destination: %v", err)
			}

			if filename != "" {
				entries, err := os.ReadDir(filename)
				if err != nil || len(entries) != 0 {
					t.Fatalf("export created temporary files: %v, %v", entries, err)
				}
			}
		})
	}
}
