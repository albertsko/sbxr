//nolint:goconst // Keep fixture fields and negative-case names literal and independent of implementation constants.
package release

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, path string, data []byte) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()

	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}

	writeFixture(t, path, data)
}

func fixtureDigest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func writeArchiveFixture(t *testing.T, dir, name string, data []byte, archives map[string]string) {
	t.Helper()
	writeFixture(t, filepath.Join(dir, name), data)
	archives[name] = fixtureDigest(data)
}

func writeChecksumsFixture(t *testing.T, dir string, archives map[string]string) {
	t.Helper()

	lines := make([]string, 0, len(archives))
	for name, digest := range archives {
		lines = append(lines, digest+"  "+name)
	}

	slices.Sort(lines)
	writeFixture(t, filepath.Join(dir, "checksums.txt"), []byte(strings.Join(lines, "\n")+"\n"))
}

func candidateFixture(t *testing.T, dir, version string) map[string]any {
	t.Helper()

	archives := map[string]string{}

	for _, target := range []string{"darwin_arm64", "linux_amd64", "linux_arm64"} {
		name := "sbxr_" + version + "_" + target + ".tar.gz"
		data := []byte(target)
		writeArchiveFixture(t, dir, name, data, archives)
	}

	name := "sbxr_" + version + "_darwin_arm64.tar.gz"
	formula := fmt.Sprintf("  url \"https://github.com/albertsko/sbxr/releases/download/v%s/%s\"\n"+
		"  sha256 \"%s\"\n  version \"%s\"\n    url \"nested\"\n", version, name, archives[name], version)
	writeFixture(t, filepath.Join(dir, "sbxr.rb"), []byte(formula))
	writeChecksumsFixture(t, dir, archives)

	record := map[string]any{
		"version":        version,
		"tag":            "v" + version,
		"archives":       archives,
		"formula_sha256": fixtureDigest([]byte(formula)),
		"guest_digest":   "sha256:" + strings.Repeat("a", 64),
		"source_digest":  "sha256:" + strings.Repeat("b", 64),
		"guest_hashes": map[string]string{
			"linux-amd64/kernel": strings.Repeat("c", 64), "linux-amd64/root.ext4": strings.Repeat("d", 64),
			"linux-arm64/kernel": strings.Repeat("e", 64), "linux-arm64/root.ext4": strings.Repeat("f", 64),
		},
	}

	guestSums := fmt.Sprintf("%s  ghcr.io/albertsko/sbxr-guest:v%s\n%s  ghcr.io/albertsko/sbxr-guest:v%s-source\n",
		record["guest_digest"], version, record["source_digest"], version)
	for _, entry := range []struct{ file, hash string }{
		{"linux-amd64/kernel", "c"},
		{"linux-amd64/root.ext4", "d"},
		{"linux-arm64/kernel", "e"},
		{"linux-arm64/root.ext4", "f"},
	} {
		guestSums += strings.Repeat(entry.hash, 64) + "  " + entry.file + "\n"
	}

	writeFixture(t, filepath.Join(dir, "guest-checksums.txt"), []byte(guestSums))
	record["guest_checksums_sha256"] = fixtureDigest([]byte(guestSums))
	writeJSON(t, filepath.Join(dir, "record.json"), record)

	return record
}

func readFixture(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func TestCheckCandidate(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, field string }{
		{"valid", ""},
		{"bad-version", "version"},
		{"extra-archive", "archive"},
		{"missing-archive", "unexpected archive set: missing sbxr_1.2.3+test_linux_amd64.tar.gz"},
		{"traversal", "unexpected archive set: missing sbxr_1.2.3+test_linux_amd64.tar.gz"},
		{"checksum-space", "checksums.txt"},
		{"checksum-duplicate", "checksums.txt"},
		{"checksum-blank", "checksums.txt"},
		{"checksum-invalid-utf8", "invalid UTF-8"},
		{"archive-digest", "digest"},
		{"formula-digest", "digest"},
		{"formula-url", "formula url"},
		{"formula-sha256", "formula sha256"},
		{"formula-version", "formula version"},
		{"formula-duplicate", "formula url"},
		{"formula-invalid-utf8", "invalid UTF-8"},
		{"missing-tag", "tag"},
		{"missing-file", "linux_amd64"},
		{"bad-record", "record.json"},
		{"crlf", ""},
		{"unicode-lines", ""},
		{"extra-file", ""},
		{"empty-tag", ""},
		{"record-bom", ""},
		{"record-utf16", ""},
		{"record-utf32", ""},
		{"record-invalid-utf8", "invalid UTF-8"},
		{"guest-digest", "guest"},
		{"source-digest", "guest"},
		{"guest-checksums", "digest"},
		{"guest-binding", "guest"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()

			version := "1.2.3+test"
			if tt.name == "bad-version" {
				version = "v1"
			}

			record := candidateFixture(t, dir, version)

			archives, ok := record["archives"].(map[string]string)
			if !ok {
				t.Fatal("fixture archives")
			}

			checksumPath := filepath.Join(dir, "checksums.txt")
			formulaPath := filepath.Join(dir, "sbxr.rb")

			switch tt.name {
			case "guest-digest":
				record["guest_digest"] = "invalid"
			case "source-digest":
				record["source_digest"] = "invalid"
			case "guest-binding":
				record["guest_digest"] = "sha256:" + strings.Repeat("1", 64)
			case "guest-checksums":
				writeFixture(t, filepath.Join(dir, "guest-checksums.txt"), []byte("tampered"))
			case "extra-archive":
				archives["extra.tar.gz"] = "bad"
			case "missing-archive":
				delete(archives, "sbxr_"+version+"_linux_amd64.tar.gz")
				archives["wrong.tar.gz"] = "bad"
			case "traversal":
				delete(archives, "sbxr_"+version+"_linux_amd64.tar.gz")
				archives["../escape.tar.gz"] = "bad"
			case "checksum-space":
				writeFixture(
					t,
					checksumPath,
					[]byte(strings.ReplaceAll(string(readFixture(t, checksumPath)), "  ", " ")),
				)
			case "checksum-duplicate", "checksum-blank":
				extra := "\n"
				if tt.name == "checksum-duplicate" {
					extra = strings.Split(string(readFixture(t, checksumPath)), "\n")[0] + "\n"
				}

				writeFixture(t, checksumPath, append(readFixture(t, checksumPath), []byte(extra)...))
			case "checksum-invalid-utf8":
				writeFixture(t, checksumPath, []byte{0xff})
			case "archive-digest":
				writeFixture(t, filepath.Join(dir, "sbxr_"+version+"_linux_amd64.tar.gz"), []byte("changed"))
			case "formula-digest":
				writeFixture(t, formulaPath, []byte("changed"))
			case "formula-url", "formula-sha256", "formula-version", "formula-duplicate", "formula-invalid-utf8":
				formula := string(readFixture(t, formulaPath))
				field := strings.TrimPrefix(tt.name, "formula-")

				formula = strings.ReplaceAll(formula, "  "+field+" ", "  "+field+" \"bad\" # ")
				if tt.name == "formula-duplicate" {
					formula += strings.Split(formula, "\n")[0] + "\n"
				}

				if tt.name == "formula-invalid-utf8" {
					formula += "\xff"
				}

				writeFixture(t, formulaPath, []byte(formula))
				record["formula_sha256"] = fixtureDigest([]byte(formula))
			case "missing-tag":
				delete(record, "tag")
			case "empty-tag":
				record["tag"] = ""
			case "missing-file":
				if err := os.Remove(filepath.Join(dir, "sbxr_"+version+"_linux_amd64.tar.gz")); err != nil {
					t.Fatal(err)
				}
			case "crlf", "unicode-lines":
				separator := "\r\n"
				if tt.name == "unicode-lines" {
					separator = "\u2028"
				}

				writeFixture(
					t,
					checksumPath,
					[]byte(strings.ReplaceAll(string(readFixture(t, checksumPath)), "\n", separator)),
				)
				formula := strings.ReplaceAll(string(readFixture(t, formulaPath)), "\n", separator)
				writeFixture(t, formulaPath, []byte(formula))
				record["formula_sha256"] = fixtureDigest([]byte(formula))
			case "extra-file":
				writeFixture(t, filepath.Join(dir, "ignored.tar.gz"), []byte("ignored"))
			}

			writeJSON(t, filepath.Join(dir, "record.json"), record)

			if tt.name == "bad-record" {
				writeFixture(t, filepath.Join(dir, "record.json"), []byte("{"))
			}

			recordPath := filepath.Join(dir, "record.json")

			switch tt.name {
			case "record-bom":
				writeFixture(t, recordPath, append([]byte{0xef, 0xbb, 0xbf}, readFixture(t, recordPath)...))
			case "record-utf16", "record-utf32":
				var encoded []byte

				for _, char := range string(readFixture(t, recordPath)) {
					if tt.name == "record-utf16" {
						encoded = binary.LittleEndian.AppendUint16(encoded, uint16(char))
					} else {
						encoded = binary.BigEndian.AppendUint32(encoded, uint32(char))
					}
				}

				writeFixture(t, recordPath, encoded)
			case "record-invalid-utf8":
				writeFixture(t, recordPath, []byte{0xff})
			}

			checkResult(t, CheckCandidate(dir), tt.field)
		})
	}
}

func checkResult(t *testing.T, err error, field string) {
	t.Helper()

	if field == "" {
		if err != nil {
			t.Fatal(err)
		}

		return
	}

	if err == nil || !strings.Contains(err.Error(), field) {
		t.Fatalf("error = %v, want field %q", err, field)
	}
}
