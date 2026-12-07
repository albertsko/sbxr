package vm_test

import (
	"os/exec"
	"strings"
	"testing"
)

func archiveFilesystemName(t *testing.T, path string) string {
	t.Helper()

	output, err := exec.CommandContext(t.Context(), "df", "-T", path).Output()
	if err != nil {
		t.Fatalf("identify test filesystem: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(string(output)), "\n")

	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 2 {
		t.Fatalf("unexpected df output: %s", output)
	}

	return fields[1]
}
