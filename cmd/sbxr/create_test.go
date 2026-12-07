package main

import (
	"io"
	"strings"
	"testing"
)

func TestCreateValidatesNameBeforePull(t *testing.T) {
	t.Parallel()

	err := run([]string{"vm", "create", "../bad", "--image", "not-a-reference"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "VM name") {
		t.Fatalf("error = %v, want VM name validation", err)
	}
}
