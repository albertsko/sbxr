package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommand(t *testing.T) {
	t.Parallel()

	const (
		arm64         = "arm64"
		configCommand = "kernel-config"
		formatCommand = "kernel-format"
	)

	binary := filepath.Join(t.TempDir(), "sbxr-build")

	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}

	config := filepath.Join(t.TempDir(), "config")

	var data []byte

	for _, name := range []string{"common", arm64} {
		part, err := os.ReadFile("../../scripts/guest-kernel/config/" + name + ".config")
		if err != nil {
			t.Fatal(err)
		}

		data = append(data, part...)
	}

	if err := os.WriteFile(config, data, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name string
		args []string
		code int
	}{
		{"missing", nil, 2},
		{"unknown", []string{"unknown"}, 2},
		{"missing argument", []string{configCommand, arm64}, 2},
		{"wrong arch", []string{configCommand, "mips", config}, 2},
		{"unknown flag", []string{formatCommand, arm64, config, "--nope"}, 2},
		{"bad number", []string{formatCommand, arm64, config, "--ram-bytes", "x"}, 2},
		{"invalid image", []string{formatCommand, arm64, config, "--ram-bytes", "100"}, 1},
		{"missing file", []string{formatCommand, arm64, config + ".absent"}, 1},
		{"config flags after", []string{
			configCommand, arm64, config,
			"--config-dir", "../../scripts/guest-kernel/config",
		}, 0},
		{"config flags before", []string{
			configCommand, "--config-dir=../../scripts/guest-kernel/config",
			arm64, config,
		}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			command := exec.CommandContext(t.Context(), binary, tt.args...)

			var stdout, stderr strings.Builder

			command.Stdout, command.Stderr = &stdout, &stderr

			err := command.Run()
			if command.ProcessState == nil || command.ProcessState.ExitCode() != tt.code {
				t.Fatalf("exit = %v, want %d: %s", err, tt.code, stderr.String())
			}

			if stdout.Len() != 0 {
				t.Fatalf("unexpected stdout: %s", stdout.String())
			}

			if tt.code == 0 && stderr.Len() != 0 {
				t.Fatalf("unexpected stderr: %s", stderr.String())
			}
		})
	}
}
