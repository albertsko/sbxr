//nolint:goconst // Independent manifest fixtures keep environment keys and expected values literal.
package kernel_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/albertsko/sbxr/internal/build/kernel"
)

func TestWriteManifestGolden(t *testing.T) {
	bin, err := filepath.Abs("testdata/bin")
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	for key, value := range map[string]string{
		"KERNEL_VERSION": "6.18.65", "KERNEL_REVISION": "sbxr.1", "KERNEL_SOURCE_SHA256": "source",
		"KERNEL_SEED_COMMIT": "commit", "KERNEL_SEED_SHA256_ARM64": "seed",
		"KERNEL_BUILDER": "builder", "KERNEL_EPOCH": "123",
	} {
		t.Setenv(key, value)
	}

	var output bytes.Buffer
	if err := kernel.WriteManifest(&output, "arm64", "fixture-release", os.DirFS("testdata/members")); err != nil {
		t.Fatal(err)
	}

	want := readFile(t, os.DirFS("testdata"), "manifest.golden")
	if !bytes.Equal(output.Bytes(), want) {
		t.Fatalf("manifest differs from Python golden:\n%s", output.Bytes())
	}

	output.Reset()

	if err := kernel.WriteManifest(&output, "arm64", "café-\x7f-😀", os.DirFS("testdata/members")); err != nil {
		t.Fatal(err)
	}

	want = readFile(t, os.DirFS("testdata"), "manifest-unicode.golden")
	if !bytes.Equal(output.Bytes(), want) {
		t.Fatalf("Unicode manifest differs from Python golden:\n%s", output.Bytes())
	}
}

func TestEmptyCompilerVersion(t *testing.T) {
	for key, value := range map[string]string{
		"KERNEL_VERSION": "1", "KERNEL_REVISION": "1", "KERNEL_SOURCE_SHA256": "source",
		"KERNEL_SEED_COMMIT": "commit", "KERNEL_SEED_SHA256_ARM64": "seed",
		"KERNEL_BUILDER": "builder", "KERNEL_EPOCH": "123",
	} {
		t.Setenv(key, value)
	}

	bin := t.TempDir()
	for _, name := range []string{"clang", "ld.lld"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", bin)

	var output bytes.Buffer
	if err := kernel.WriteManifest(&output, "arm64", "release", os.DirFS("testdata/members")); err == nil {
		t.Fatal("accepted empty compiler output")
	}
}
