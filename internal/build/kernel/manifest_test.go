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
}
