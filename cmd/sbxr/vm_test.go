package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenVMConfig(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "vm.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	file, err := openVMConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenVMConfigRejectsPermissions(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "vm.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := openVMConfig(path)
	if err == nil || !strings.Contains(err.Error(), "want 0600") {
		t.Fatalf("openVMConfig() error = %v, want permission error", err)
	}
}

func TestHiddenCommandUsage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "vm", args: []string{"__vm"}, want: "usage: sbxr __vm"},
		{name: "netkeep", args: []string{"__netkeep"}, want: "usage: sbxr __netkeep"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			err := run(tt.args, &stdout, &stderr)
			if !errors.Is(err, errUsage) {
				t.Fatalf("run(%q) error = %v, want %v", tt.args, err, errUsage)
			}

			if !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("run(%q) stderr = %q, want it to contain %q", tt.args, stderr.String(), tt.want)
			}
		})
	}
}
