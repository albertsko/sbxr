package kernel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Stage validates and publishes a pinned kernel archive.
func Stage(archive, dest, arch string) error {
	if arch != archARM64 && arch != archAMD64 {
		return fmt.Errorf("unknown architecture: %s", arch)
	}

	digest, err := memberDigest(os.DirFS(filepath.Dir(archive)), filepath.Base(archive))
	if err != nil {
		return err
	}

	if digest != os.Getenv("KERNEL_ARCHIVE_SHA256_"+strings.ToUpper(arch)) {
		return errors.New("kernel archive digest mismatch")
	}

	temp, err := os.MkdirTemp(filepath.Dir(dest), ".kernel-")
	if err != nil {
		return fmt.Errorf("create staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(temp) }() // Remove unpublished temporary files on failure.

	stage := filepath.Join(temp, "validated")
	if err := os.Mkdir(stage, 0o777); err != nil { //nolint:gosec // Public artifacts honor the caller's umask.
		return fmt.Errorf("create validated directory: %w", err)
	}

	if err := unpackKernel(archive, stage); err != nil {
		return err
	}

	if err := verifyStage(stage, arch); err != nil {
		return err
	}

	if err := stageNotice(stage); err != nil {
		return err
	}

	if err := os.Rename(stage, dest); err != nil {
		return fmt.Errorf("publish kernel: %w", err)
	}

	return nil
}

func kernelMembers() map[string]bool {
	return map[string]bool{
		"kernel": true, "System.map": true, "kernel.config": true, "modules.builtin": true,
		"modules.builtin.modinfo": true, "COPYING": true, "NOTICE": true,
	}
}

func unpackKernel(archive, stage string) error {
	file, err := os.Open(archive)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer func() { _ = file.Close() }()

	gz, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("open gzip: %w", err)
	}

	defer func() { _ = gz.Close() }()

	reader := tar.NewReader(gz)
	remaining := kernelMembers()
	remaining["manifest.json"] = true

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}

		if !remaining[header.Name] || header.Typeflag != tar.TypeReg {
			return fmt.Errorf("unexpected archive member: %s", header.Name)
		}

		if header.Size <= 0 {
			return fmt.Errorf("empty kernel member: %s", header.Name)
		}

		delete(remaining, header.Name)

		name := filepath.Join(stage, header.Name) //nolint:gosec // Exact member allowlist above excludes all paths.
		if err := extractKernelMember(reader, name); err != nil {
			return err
		}
	}

	if len(remaining) != 0 {
		return fmt.Errorf("missing kernel members: %v", remaining)
	}

	return nil
}

func extractKernelMember(reader io.Reader, name string) error {
	//nolint:gosec // Respect the caller's umask.
	file, err := os.OpenFile(
		name,
		os.O_WRONLY|os.O_CREATE|os.O_EXCL,
		0o666,
	)
	if err != nil {
		return fmt.Errorf("create kernel member: %w", err)
	}

	_, copyErr := io.Copy(file, reader)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return fmt.Errorf("extract kernel member: %w", err)
	}

	return nil
}

func verifyStage(stage, arch string) error {
	data, err := readStageText(stage, "manifest.json")
	if err != nil {
		return err
	}

	var manifest map[string]any

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	if err := decoder.Decode(&manifest); err != nil {
		return fmt.Errorf("decode kernel manifest: %w", err)
	}

	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("trailing data in kernel manifest")
	}

	expected, err := stageIdentity(arch)
	if err != nil {
		return err
	}

	files := make(map[string]any)

	for name := range kernelMembers() {
		digest, err := memberDigest(os.DirFS(stage), name)
		if err != nil {
			return err
		}

		files[name] = digest
	}

	expected["files"] = files
	for key, value := range expected {
		if number, ok := value.(json.Number); ok {
			if !sameNumber(manifest[key], number) {
				return fmt.Errorf("invalid kernel manifest %s", key)
			}

			continue
		}

		if !reflect.DeepEqual(manifest[key], value) {
			return fmt.Errorf("invalid kernel manifest %s", key)
		}
	}

	config, err := readStageText(stage, "kernel.config")
	if err != nil {
		return err
	}

	if err := CheckConfig(arch, config, os.DirFS("scripts/guest-kernel/config")); err != nil {
		return fmt.Errorf("kernel config: %w", err)
	}

	kernel, err := os.ReadFile(filepath.Join(stage, "kernel"))
	if err != nil {
		return fmt.Errorf("read kernel: %w", err)
	}

	if err := CheckFormat(arch, kernel, 536870912, 33554432); err != nil {
		return fmt.Errorf("kernel format: %w", err)
	}

	return nil
}

func stageIdentity(arch string) (map[string]any, error) {
	builder := os.Getenv("KERNEL_BUILDER_" + strings.ToUpper(arch))
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(builder) {
		return nil, fmt.Errorf("missing or invalid %s builder pin", arch)
	}

	release := os.Getenv("KERNEL_VERSION") + "-" + os.Getenv("KERNEL_REVISION")
	if !regexp.MustCompile(`^[0-9][a-zA-Z0-9.+-]*$`).MatchString(release) ||
		os.Getenv("KERNEL_RELEASE_TAG") != "guest-kernel-v"+release {
		return nil, errors.New("kernel release identity")
	}

	epoch, err := strconv.ParseInt(os.Getenv("KERNEL_EPOCH"), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("kernel epoch: %w", err)
	}

	expected := map[string]any{
		"schema":  json.Number("1"),
		"arch":    arch,
		"format":  map[string]string{archARM64: "raw", archAMD64: "elf"}[arch],
		"release": release,
		"epoch":   json.Number(strconv.FormatInt(epoch, 10)),
		"builder": "sbxr-kernel-builder@" + builder,
	}
	for key, variable := range map[string]string{
		"version": "KERNEL_VERSION", "revision": "KERNEL_REVISION", "source_sha256": "KERNEL_SOURCE_SHA256",
		"seed_commit": "KERNEL_SEED_COMMIT", "seed_sha256": "KERNEL_SEED_SHA256_" + strings.ToUpper(arch),
	} {
		value, found := os.LookupEnv(variable)
		if !found {
			return nil, fmt.Errorf("missing %s", variable)
		}

		expected[key] = value
	}

	return expected, nil
}

func sameNumber(value any, want json.Number) bool {
	if boolean, ok := value.(bool); ok {
		value = json.Number("0")
		if boolean {
			value = json.Number("1")
		}
	}

	number, ok := value.(json.Number)
	if !ok {
		return false
	}

	got, ok := new(big.Rat).SetString(string(number))
	if !ok {
		return false
	}

	expected, ok := new(big.Rat).SetString(string(want))

	return ok && got.Cmp(expected) == 0
}

func stageNotice(stage string) error {
	release := os.Getenv("KERNEL_VERSION") + "-" + os.Getenv("KERNEL_REVISION")

	hash := os.Getenv("KERNEL_SOURCE_ARCHIVE_SHA256")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(hash) {
		return errors.New("invalid corresponding source digest")
	}

	template, err := readStageText("packaging", "kernel-NOTICE.txt")
	if err != nil {
		return err
	}

	notice, err := readStageText(stage, "NOTICE")
	if err != nil {
		return err
	}

	source := "https://github.com/albertsko/sbxr/releases/download/" + os.Getenv("KERNEL_RELEASE_TAG") +
		"/sbxr-kernel-v" + release + "-source.tar.gz"

	newlines := strings.NewReplacer("\r\n", "\n", "\r", "\n")
	templateText := newlines.Replace(string(template))
	text := strings.NewReplacer("{source}", source, "{sha256}", hash, "{release}", release).Replace(templateText)

	name := filepath.Join(stage, "kernel-NOTICE.txt")

	content := []byte(text + "\n" + newlines.Replace(string(notice)))
	if err := os.WriteFile(name, content, 0o666); err != nil { //nolint:gosec // Private path, honoring caller umask.
		return fmt.Errorf("write kernel notice: %w", err)
	}

	return nil
}

func readStageText(directory, name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(directory, name))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}

	if !utf8.Valid(data) {
		return nil, fmt.Errorf("invalid UTF-8 in %s", name)
	}

	return data, nil
}
