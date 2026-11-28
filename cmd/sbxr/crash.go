package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"

	"github.com/albertsko/sbxr/internal/assert"
)

const envStateHome = "XDG_STATE_HOME"

// crashDir returns $XDG_STATE_HOME/sbxr/crash, with the XDG default.
func crashDir() (string, error) {
	// The XDG spec says to ignore a relative path.
	if dir := os.Getenv(envStateHome); filepath.IsAbs(dir) {
		return filepath.Join(dir, "sbxr", "crash"), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find crash directory: %w", err)
	}

	return filepath.Join(home, ".local", "state", "sbxr", "crash"), nil
}

// openCrashFile creates a private crash file for this process in dir. Runtime
// crashes and failed assertions write to it.
func openCrashFile(dir string) (*os.File, error) {
	err := os.MkdirAll(dir, 0o700) //nolint:gosec // dir comes from the user's own environment.
	if err != nil {
		return nil, fmt.Errorf("create crash directory: %w", err)
	}

	// CreateTemp creates the file with mode 0600 and fails if it exists.
	f, err := os.CreateTemp(dir, "sbxr-"+strconv.Itoa(os.Getpid())+"-*.log")
	if err != nil {
		return nil, fmt.Errorf("create crash file: %w", err)
	}

	err = debug.SetCrashOutput(f, debug.CrashOptions{})
	if err != nil {
		removeErr := os.Remove(f.Name()) //nolint:gosec // The name comes from CreateTemp in the crash directory.

		return nil, errors.Join(fmt.Errorf("set crash output: %w", err), f.Close(), removeErr)
	}

	assert.SetCrashFile(f)

	return f, nil
}

// removeEmptyCrashFile removes the crash file after a run that wrote nothing
// to it, so clean runs leave no files behind.
func removeEmptyCrashFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat crash file: %w", err)
	}

	if info.Size() > 0 {
		return nil
	}

	err = os.Remove(f.Name()) //nolint:gosec // The name comes from CreateTemp in the crash directory.
	if err != nil {
		return fmt.Errorf("remove empty crash file: %w", err)
	}

	return nil
}
