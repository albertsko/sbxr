package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	initFlag = "--init"
	outFlag  = "--out"
)

func TestCommand(t *testing.T) {
	t.Parallel()

	const (
		arm64         = "arm64"
		configCommand = "kernel-config"
		formatCommand = "kernel-format"
		ramFlag       = "--ram-bytes"
	)

	executable := filepath.Join(t.TempDir(), "sbxr-build")

	build := exec.CommandContext(t.Context(), "go", "build", "-o", executable, ".")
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

	image := make([]byte, 128)
	copy(image[56:], "ARM\x64")
	binary.LittleEndian.PutUint64(image[16:], 4096)
	binary.LittleEndian.PutUint64(image[24:], 2)

	imagePath := filepath.Join(t.TempDir(), "kernel")
	if err := os.WriteFile(imagePath, image, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name string
		args []string
		code int
	}{
		{"missing", nil, 2},
		{"unknown", []string{"unknown"}, 2},
		{"initramfs missing flags", []string{"initramfs"}, 2},
		{"initramfs invalid ELF", []string{
			"initramfs", initFlag, config, outFlag, filepath.Join(t.TempDir(), "archive"),
		}, 1},
		{"stage missing args", []string{"kernel-stage"}, 2},
		{"rootfs missing args", []string{"rootfs-verify"}, 2},
		{"prune missing args", []string{"image-prune"}, 2},
		{"prune outside cache", []string{"image-prune", t.TempDir()}, 0},
		{"archives missing args", []string{"release-check-archives"}, 2},
		{"candidate missing args", []string{"release-check-candidate"}, 2},
		{"archives invalid version", []string{"release-check-archives", t.TempDir(), "v1"}, 1},
		{"candidate missing record", []string{"release-check-candidate", t.TempDir()}, 1},
		{"missing argument", []string{configCommand, arm64}, 2},
		{"wrong arch", []string{configCommand, "mips", config}, 2},
		{"unknown flag", []string{formatCommand, arm64, config, "--nope"}, 2},
		{"bad number", []string{formatCommand, arm64, config, ramFlag, "x"}, 2},
		{"invalid image", []string{formatCommand, arm64, config, ramFlag, "100"}, 1},
		{"missing file", []string{formatCommand, arm64, config + ".absent"}, 1},
		{"decimal leading zero", []string{formatCommand, arm64, imagePath, "--initrd-bytes", "08"}, 0},
		{"decimal RAM", []string{formatCommand, arm64, imagePath, ramFlag, "04000000", "--initrd-bytes", "0"}, 0},
		{"upper RAM", []string{formatCommand, arm64, imagePath, ramFlag, "18446744073709551615"}, 0},
		{"hex rejected", []string{formatCommand, arm64, imagePath, ramFlag, "0x20000000"}, 2},
		{"overflow rejected", []string{formatCommand, arm64, imagePath, ramFlag, "18446744073709551616"}, 2},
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
			command := exec.CommandContext(t.Context(), executable, tt.args...)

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

func TestInitramfsFailurePreservesOutput(t *testing.T) {
	t.Parallel()

	out := filepath.Join(t.TempDir(), "archive")
	if err := os.WriteFile(out, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := writeInitramfs([]string{
		initFlag, out + ".missing", outFlag, out,
	}); err == nil || !strings.Contains(err.Error(), "read init") {
		t.Fatal("expected missing init error", err)
	}

	if err := writeInitramfs([]string{initFlag, out, outFlag, out}); err == nil ||
		!strings.Contains(err.Error(), "not a static 64-bit ELF") {
		t.Fatal("expected invalid ELF error", err)
	}

	data, err := os.ReadFile(out)
	if err != nil || string(data) != "existing" {
		t.Fatalf("failed build changed existing output: %q, %v", data, err)
	}
}

func TestInitramfsSuccess(t *testing.T) {
	t.Parallel()

	init := filepath.Join(t.TempDir(), "init")
	out := filepath.Join(t.TempDir(), "archive")

	data := append([]byte("\x7fELF\x02"), make([]byte, 59)...)
	if err := os.WriteFile(init, data, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := writeInitramfs([]string{initFlag, init, outFlag, out}); err != nil {
		t.Fatal(err)
	}

	archive, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}

	if len(archive) != 304 || string(archive[:6]) != "070701" ||
		string(archive[110:115]) != "init\x00" || !bytes.Equal(archive[116:180], data) ||
		string(archive[290:301]) != "TRAILER!!!\x00" {
		t.Fatalf("unexpected archive: %x", archive)
	}
}
