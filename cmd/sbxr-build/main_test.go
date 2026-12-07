package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/host/roots"
)

const (
	crunFlag   = "--crun"
	mke2fsFlag = "--mke2fs"
	initFlag   = "--init"
	outFlag    = "--out"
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
			"initramfs", crunFlag, config, mke2fsFlag, config,
			initFlag, config, outFlag, filepath.Join(t.TempDir(), "archive"),
		}, 1},
		{"retired manifest", []string{"kernel-manifest", arm64, config}, 2},
		{"retired stage", []string{"kernel-stage", config, imagePath, t.TempDir()}, 2},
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
		crunFlag, out, mke2fsFlag, out, initFlag, out + ".missing", outFlag, out,
	}); err == nil || !strings.Contains(err.Error(), "read init") {
		t.Fatal("expected missing init error", err)
	}

	if err := writeInitramfs([]string{crunFlag, out, mke2fsFlag, out, initFlag, out, outFlag, out}); err == nil ||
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

	data := make([]byte, 128)
	copy(data, "\x7fELF\x02\x01\x01")
	binary.LittleEndian.PutUint16(data[16:], 2)
	binary.LittleEndian.PutUint16(data[18:], 183)
	binary.LittleEndian.PutUint32(data[20:], 1)
	binary.LittleEndian.PutUint64(data[32:], 64)
	binary.LittleEndian.PutUint16(data[52:], 64)
	binary.LittleEndian.PutUint16(data[54:], 56)
	binary.LittleEndian.PutUint16(data[56:], 1)
	binary.LittleEndian.PutUint32(data[64:], 1)
	binary.LittleEndian.PutUint64(data[24:], 4096)
	binary.LittleEndian.PutUint32(data[68:], 5)
	binary.LittleEndian.PutUint64(data[72:], 120)
	binary.LittleEndian.PutUint64(data[80:], 4096)
	binary.LittleEndian.PutUint64(data[96:], 8)
	binary.LittleEndian.PutUint64(data[104:], 8)

	if err := os.WriteFile(init, data, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := writeInitramfs([]string{crunFlag, init, mke2fsFlag, init, initFlag, init, outFlag, out}); err != nil {
		t.Fatal(err)
	}

	archive, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}

	if string(archive[:6]) != "070701" ||
		string(archive[110:115]) != "init\x00" || !bytes.Equal(archive[116:244], data) ||
		!bytes.Contains(archive, []byte("mozilla.pem\x00")) || !bytes.Contains(archive, roots.PEM()) ||
		!bytes.HasSuffix(archive, []byte("TRAILER!!!\x00\x00\x00\x00")) {
		t.Fatal("archive lacks executable, Mozilla roots, or trailer")
	}
}
