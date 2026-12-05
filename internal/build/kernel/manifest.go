package kernel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"unicode/utf16"
)

// WriteManifest writes the revision 1 manifest for the staged archive members.
func WriteManifest(w io.Writer, arch, release string, members fs.FS) error {
	format := map[string]string{archARM64: "raw", archAMD64: "elf"}[arch]
	if format == "" {
		return fmt.Errorf("unknown architecture: %s", arch)
	}

	manifest := map[string]any{"schema": 1, "arch": arch, "format": format, "release": release}
	for key, variable := range map[string]string{
		"version": "KERNEL_VERSION", "revision": "KERNEL_REVISION", "source_sha256": "KERNEL_SOURCE_SHA256",
		"seed_commit": "KERNEL_SEED_COMMIT", "seed_sha256": "KERNEL_SEED_SHA256_" + strings.ToUpper(arch),
		"builder": "KERNEL_BUILDER",
	} {
		value, found := os.LookupEnv(variable)
		if !found {
			return fmt.Errorf("missing %s", variable)
		}

		manifest[key] = value
	}

	epoch, err := strconv.ParseInt(os.Getenv("KERNEL_EPOCH"), 10, 64)
	if err != nil {
		return fmt.Errorf("KERNEL_EPOCH: %w", err)
	}

	manifest["epoch"] = epoch

	for key, program := range map[string]string{"clang": "clang", "lld": "ld.lld"} {
		output, err := exec.CommandContext(context.Background(), program, "--version").Output()
		if err != nil {
			return fmt.Errorf("%s version: %w", program, err)
		}

		if len(output) == 0 {
			return fmt.Errorf("%s version: empty output", program)
		}

		line, _, _ := strings.Cut(string(output), "\n")
		manifest[key] = strings.TrimSuffix(line, "\r")
	}

	files := make(map[string]string)

	for _, name := range []string{
		"kernel", "kernel.config", "System.map", "modules.builtin", "modules.builtin.modinfo", "COPYING", "NOTICE",
	} {
		digest, err := memberDigest(members, name)
		if err != nil {
			return err
		}

		files[name] = digest
	}

	manifest["files"] = files

	var buffer bytes.Buffer

	encoder := json.NewEncoder(&buffer)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)

	if err := encoder.Encode(manifest); err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}

	var escaped strings.Builder

	for _, r := range buffer.String() {
		switch {
		case r < 0x7f:
			escaped.WriteRune(r)
		case r <= 0xffff:
			fmt.Fprintf(&escaped, "\\u%04x", r)
		default:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&escaped, "\\u%04x\\u%04x", high, low)
		}
	}

	if _, err := io.WriteString(w, escaped.String()); err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}

	return nil
}

func memberDigest(members fs.FS, name string) (string, error) {
	member, err := members.Open(name)
	if err != nil {
		return "", fmt.Errorf("open member: %w", err)
	}
	defer func() { _ = member.Close() }() // Read-only close cannot affect the digest.

	hash := sha256.New()
	if _, err := io.Copy(hash, member); err != nil {
		return "", fmt.Errorf("hash %s: %w", name, err)
	}

	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}
