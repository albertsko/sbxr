//nolint:goconst // Literal manifest keys and member names keep the independent fixture readable.
package kernel_test

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/build/kernel"
)

func stageFixture(t *testing.T, arches ...string) (map[string][]byte, map[string]any) {
	t.Helper()
	t.Chdir("../../..")

	arch := "arm64"
	if len(arches) != 0 {
		arch = arches[0]
	}

	for key, value := range map[string]string{
		"KERNEL_VERSION": "6.18.65", "KERNEL_REVISION": "sbxr.1",
		"KERNEL_RELEASE_TAG": "guest-kernel-v6.18.65-sbxr.1", "KERNEL_EPOCH": "1",
		"KERNEL_SOURCE_SHA256": strings.Repeat("a", 64), "KERNEL_SEED_COMMIT": strings.Repeat("b", 40),
		"KERNEL_SEED_SHA256_ARM64":     strings.Repeat("c", 64),
		"KERNEL_SEED_SHA256_AMD64":     strings.Repeat("c", 64),
		"KERNEL_SOURCE_ARCHIVE_SHA256": strings.Repeat("d", 64),
		"KERNEL_BUILDER_ARM64":         "sha256:" + strings.Repeat("1", 64),
		"KERNEL_BUILDER_AMD64":         "sha256:" + strings.Repeat("2", 64),
	} {
		t.Setenv(key, value)
	}

	files := make(map[string][]byte)
	for _, name := range []string{
		"kernel", "System.map", "kernel.config", "modules.builtin", "modules.builtin.modinfo", "COPYING", "NOTICE",
	} {
		files[name] = []byte("fixture\n")
	}

	files["kernel"] = armImage()
	if arch == "amd64" {
		files["kernel"] = elfImage()
	}

	files["kernel.config"] = nil

	for _, part := range []string{"common", arch} {
		data, err := os.ReadFile("scripts/guest-kernel/config/" + part + ".config")
		if err != nil {
			t.Fatal(err)
		}

		files["kernel.config"] = append(files["kernel.config"], data...)
	}

	manifest := map[string]any{
		"schema": 1, "arch": arch,
		"release": "6.18.65-sbxr.1",
		"version": "6.18.65", "revision": "sbxr.1", "source_sha256": strings.Repeat("a", 64),
		"builder":     "sbxr-kernel-builder@" + os.Getenv("KERNEL_BUILDER_"+strings.ToUpper(arch)),
		"seed_commit": strings.Repeat("b", 40), "seed_sha256": strings.Repeat("c", 64), "epoch": 1,
	}

	return files, manifest
}

func TestStageAcceptsLegacyFormat(t *testing.T) { //nolint:paralleltest // Fixture changes process state.
	files, manifest := stageFixture(t)
	manifest["format"] = "raw"
	archive := packStage(t, files, manifest, nil)

	if err := kernel.Stage(archive, filepath.Join(t.TempDir(), "stage"), "arm64"); err != nil {
		t.Fatal(err)
	}
}

func packStage(t *testing.T, files map[string][]byte, manifest map[string]any, extra *tar.Header) string {
	t.Helper()

	digests := make(map[string]string)
	for name, data := range files {
		digests[name] = fmt.Sprintf("%x", sha256.Sum256(data))
	}

	if _, exists := manifest["files"]; !exists {
		manifest["files"] = digests
	}

	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(t.TempDir(), "archive.tar.gz")

	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}

	gz := gzip.NewWriter(file)

	tw := tar.NewWriter(gz)

	for name, content := range files {
		if extra != nil && extra.Name == name && extra.Typeflag != tar.TypeReg && extra.Typeflag != 0 {
			if err := tw.WriteHeader(extra); err != nil {
				t.Fatal(err)
			}

			extra = nil

			continue
		}

		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}

		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}

	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}

	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}

	if extra != nil {
		if err := tw.WriteHeader(extra); err != nil {
			t.Fatal(err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("KERNEL_ARCHIVE_SHA256_ARM64", fmt.Sprintf("%x", sha256.Sum256(content)))
	t.Setenv("KERNEL_ARCHIVE_SHA256_AMD64", fmt.Sprintf("%x", sha256.Sum256(content)))

	return archive
}

func TestStage(t *testing.T) { //nolint:paralleltest // Fixture sets environment and the repository working directory.
	files, manifest := stageFixture(t)
	archive := packStage(t, files, manifest, nil)

	dest := filepath.Join(t.TempDir(), "stage")
	if err := kernel.Stage(archive, dest, "arm64"); err != nil {
		t.Fatal(err)
	}

	notice, err := os.ReadFile(filepath.Join(dest, "kernel-NOTICE.txt"))
	if err != nil {
		t.Fatal(err)
	}

	golden, err := os.ReadFile("internal/build/kernel/testdata/stage-notice.golden")
	if err != nil {
		t.Fatal(err)
	}

	if string(notice) != string(golden) {
		t.Fatal("notice differs from golden")
	}

	if !strings.Contains(string(notice), strings.Repeat("d", 64)) ||
		!strings.Contains(string(notice), "sbxr-kernel-v6.18.65-sbxr.1-source.tar.gz") {
		t.Fatal("missing source identity")
	}
}

func TestStageRejectsMembers(t *testing.T) { //nolint:paralleltest // Fixture changes environment and working directory.
	for _, extra := range []*tar.Header{ //nolint:paralleltest // Subtests use process-global environment and directory.
		{Name: "../outside"},
		{Name: "/outside"},
		{Name: "kernel"},
		{Name: "kernel", Typeflag: tar.TypeSymlink, Linkname: "NOTICE"},
		{Name: "kernel", Typeflag: tar.TypeLink, Linkname: "NOTICE"},
		{Name: "kernel", Typeflag: tar.TypeChar},
		{Name: "kernel", Typeflag: tar.TypeBlock},
	} {
		t.Run(fmt.Sprintf("%s-%d", extra.Name, extra.Typeflag), func(t *testing.T) {
			files, manifest := stageFixture(t)
			archive := packStage(t, files, manifest, extra)

			dest := filepath.Join(t.TempDir(), "stage")

			err := kernel.Stage(archive, dest, "arm64")
			if err == nil || !strings.Contains(err.Error(), "unexpected archive member: "+extra.Name) {
				t.Fatalf("did not reject unexpected archive member: %v", err)
			}

			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Fatal("published rejected archive")
			}
		})
	}
}

func TestStageRejectsInvalidContent(t *testing.T) {
	for _, problem := range []string{
		"digest", "files", "arch", "release", "builder", "missing", "empty", "kernel", "kernel.config",
		"notice-utf8", "config-utf8", "source-digest", "release-tag", "builder-pin", "epoch-precision",
	} {
		t.Run(problem, func(t *testing.T) {
			files, manifest := stageFixture(t)

			switch problem {
			case "files":
				manifest["files"] = map[string]string{}
			case "arch":
				manifest["arch"] = "amd64"
			case "release":
				manifest["release"] = "../bad"
			case "builder":
				manifest["builder"] = "sbxr-kernel-builder@sha256:" + strings.Repeat("2", 64)
			case "missing":
				delete(files, "System.map")
			case "empty":
				files["System.map"] = nil
			case "kernel", "kernel.config":
				files[problem] = []byte("invalid")
			case "notice-utf8":
				files["NOTICE"] = []byte{0xff}
			case "config-utf8":
				files["kernel.config"] = append(files["kernel.config"], 0xff)
			case "source-digest":
				t.Setenv("KERNEL_SOURCE_ARCHIVE_SHA256", "bad")
			case "release-tag":
				t.Setenv("KERNEL_RELEASE_TAG", "wrong")
			case "builder-pin":
				t.Setenv("KERNEL_BUILDER_ARM64", "invalid")
			case "epoch-precision":
				t.Setenv("KERNEL_EPOCH", "9007199254740993")

				manifest["epoch"] = int64(9007199254740992)
			}

			archive := packStage(t, files, manifest, nil)
			if problem == "digest" {
				t.Setenv("KERNEL_ARCHIVE_SHA256_ARM64", strings.Repeat("0", 64))
			}

			dest := filepath.Join(t.TempDir(), "stage")
			if err := kernel.Stage(archive, dest, "arm64"); err == nil {
				t.Fatal("accepted invalid", problem)
			}

			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Fatal("published rejected archive")
			}
		})
	}
}

func TestNativeBuilderPairing(t *testing.T) { //nolint:paralleltest // Fixture changes process state.
	for _, arch := range []string{"arm64", "amd64"} { //nolint:paralleltest // Subtests share process state.
		t.Run(arch, func(t *testing.T) {
			files, manifest := stageFixture(t, arch)

			archive := packStage(t, files, manifest, nil)
			if err := kernel.Stage(archive, filepath.Join(t.TempDir(), "native"), arch); err != nil {
				t.Fatal(err)
			}

			other := map[string]string{"arm64": "amd64", "amd64": "arm64"}[arch]
			manifest["builder"] = "sbxr-kernel-builder@" + os.Getenv("KERNEL_BUILDER_"+strings.ToUpper(other))
			archive = packStage(t, files, manifest, nil)
			dest := filepath.Join(t.TempDir(), "foreign")

			err := kernel.Stage(archive, dest, arch)
			if err == nil || !strings.Contains(err.Error(), "invalid kernel manifest builder") {
				t.Fatalf("did not reject %s builder for %s: %v", other, arch, err)
			}

			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Fatal("published rejected archive")
			}
		})
	}
}

func TestStageRejectsDigestBeforeParsing(t *testing.T) {
	stageFixture(t)

	archive := filepath.Join(t.TempDir(), "not-a-tar")
	if err := os.WriteFile(archive, []byte("not a tar"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("KERNEL_ARCHIVE_SHA256_ARM64", strings.Repeat("0", 64))

	err := kernel.Stage(archive, filepath.Join(t.TempDir(), "dest"), "arm64")
	if err == nil || !strings.Contains(err.Error(), "archive digest mismatch") {
		t.Fatalf("parsed archive before validating its digest: %v", err)
	}
}

func TestStageNormalizesNoticeNewlines(t *testing.T) { //nolint:paralleltest // Fixture changes process state.
	for _, newline := range []string{"\r\n", "\r"} { //nolint:paralleltest // Subtests share process state.
		t.Run(fmt.Sprintf("%q", newline), func(t *testing.T) {
			files, manifest := stageFixture(t)
			files["NOTICE"] = []byte("fixture" + newline)
			archive := packStage(t, files, manifest, nil)

			dest := filepath.Join(t.TempDir(), "stage")
			if err := kernel.Stage(archive, dest, "arm64"); err != nil {
				t.Fatal(err)
			}

			got, err := os.ReadFile(filepath.Join(dest, "kernel-NOTICE.txt"))
			if err != nil {
				t.Fatal(err)
			}

			want, err := os.ReadFile("internal/build/kernel/testdata/stage-notice.golden")
			if err != nil {
				t.Fatal(err)
			}

			if string(got) != string(want) {
				t.Fatalf("notice newline %q differs from golden", newline)
			}
		})
	}
}
