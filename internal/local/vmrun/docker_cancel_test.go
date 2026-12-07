package vmrun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerCancelReportsTerminalError(t *testing.T) {
	t.Parallel()

	console := filepath.Join(t.TempDir(), "console.log")
	if err := os.WriteFile(console, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	failure := errors.New("guest rejected cancellation")

	var reported error

	cancelDocker(func(context.Context) error { return failure }, console, func(err error) { reported = err })

	if !errors.Is(reported, failure) {
		t.Fatalf("reported error = %v", reported)
	}

	data, err := os.ReadFile(console)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(data), failure.Error()) {
		t.Fatalf("console missing cancellation error: %q", data)
	}
}
