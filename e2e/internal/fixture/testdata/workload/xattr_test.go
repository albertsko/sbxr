package main

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMissingXattrReportsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owned")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	err := checkImageXattr(path, "user.bytes", "610062")
	if err == nil || !strings.Contains(err.Error(), "user.bytes") {
		t.Fatalf("missing xattr: %v", err)
	}
}

func TestXattrMismatchReportsBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owned")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(path, "user.bytes", []byte{1}, 0); err != nil {
		t.Fatal(err)
	}
	err := checkImageXattr(path, "user.bytes", "02")
	if err == nil || !strings.Contains(err.Error(), "want 02") || !strings.Contains(err.Error(), "got 01") {
		t.Fatalf("mismatch: %v", err)
	}
}
