package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestLegacyCommandsAbsent(t *testing.T) {
	t.Setenv("CLICOLOR_FORCE", "1")
	t.Setenv("FORCE_COLOR", "1")
	t.Setenv("TERM", "xterm-256color")

	for _, args := range [][]string{{"init"}, {"config"}} {
		var stdout, stderr bytes.Buffer

		err := run(args, &stdout, &stderr)
		if err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Fatalf("%v: error = %v, want unknown command", args, err)
		}
	}

	var stdout, stderr bytes.Buffer
	if err := run([]string{"--help"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(stdout.String(), "\x1b") {
		t.Fatalf("help contains ANSI: %q", stdout.String())
	}
}

func TestArchiveCommandHelp(t *testing.T) {
	t.Parallel()

	for _, form := range []string{"export NAME FILE", "import FILE NAME"} {
		var stdout, stderr bytes.Buffer

		name, _, _ := strings.Cut(form, " ")
		if err := run([]string{"vm", name, upgradeHelpFlag}, &stdout, &stderr); err != nil {
			t.Fatal(err)
		}

		if !strings.Contains(stdout.String(), "sbxr vm "+form) || stderr.Len() != 0 {
			t.Fatalf("help: stdout=%q stderr=%q", stdout.String(), stderr.String())
		}

		for _, flag := range []string{"--overwrite", "--force", daemonJSONFlag, "--autostart"} {
			if strings.Contains(stdout.String(), flag) {
				t.Errorf("unexpected flag %s", flag)
			}
		}
	}
}
