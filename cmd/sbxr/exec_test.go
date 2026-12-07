package main

import (
	"bytes"
	"os"
	"os/exec"
	"runtime"
	"testing"
)

func TestRedirectedExecOutputDoesNotAllocateTTY(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_T8_TTY_TEST") == "1" {
		if !execTerminal(os.Stdin, os.Stdout) {
			t.Fatal("script did not provide terminals")
		}

		if execTerminal(os.Stdin, &bytes.Buffer{}) {
			t.Fatal("redirected stdout still allocated TTY")
		}

		return
	}

	if runtime.GOOS != "darwin" {
		t.Skip("macOS script terminal driver")
	}

	command := exec.CommandContext(
		t.Context(),
		"script",
		"-q",
		"/dev/null",
		os.Args[0],
		"-test.run=^TestRedirectedExecOutputDoesNotAllocateTTY$",
	)

	command.Env = append(os.Environ(), "SBXR_T8_TTY_TEST=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("terminal selection: %v\n%s", err, output)
	}
}
