// Package release validates staged release archives and publication candidates.
package release

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

var versionPattern = regexp.MustCompile(`^[0-9][0-9A-Za-z.+-]*$`)

// CheckCandidate checks publication files against the candidate record.
func CheckCandidate(dir string) error {
	var record map[string]json.RawMessage
	if err := readRecord(filepath.Join(dir, "record.json"), &record); err != nil {
		return err
	}

	var version string
	if err := json.Unmarshal(record["version"], &version); err != nil || !versionPattern.MatchString(version) {
		return fmt.Errorf("invalid version: %s", record["version"])
	}

	var archives map[string]string
	if err := json.Unmarshal(record["archives"], &archives); err != nil {
		return fmt.Errorf("archives: %w", err)
	}

	names := archiveNames(version)
	if len(archives) != len(names) {
		return fmt.Errorf("unexpected archive set")
	}

	for _, name := range names {
		if _, ok := archives[name]; !ok {
			return fmt.Errorf("unexpected archive set: missing %s", name)
		}
	}

	if err := checkChecksums(dir, archives); err != nil {
		return err
	}

	var formulaDigest string
	if err := json.Unmarshal(record["formula_sha256"], &formulaDigest); err != nil {
		return fmt.Errorf("formula_sha256: %w", err)
	}

	for name, want := range archives {
		if err := checkDigest(filepath.Join(dir, name), want); err != nil {
			return err
		}
	}

	if err := checkDigest(filepath.Join(dir, "sbxr.rb"), formulaDigest); err != nil {
		return err
	}

	if err := checkFormula(dir, version, archives[names[0]]); err != nil {
		return err
	}

	if _, ok := record["tag"]; !ok {
		return fmt.Errorf("missing tag")
	}

	return checkGuestChecksums(dir, version, record)
}

func checkGuestChecksums(dir, version string, record map[string]json.RawMessage) error {
	var (
		guest, source, digest string
		hashes                map[string]string
	)
	if json.Unmarshal(record["guest_digest"], &guest) != nil || !ociPattern.MatchString(guest) ||
		json.Unmarshal(record["source_digest"], &source) != nil || !ociPattern.MatchString(source) ||
		json.Unmarshal(record["guest_hashes"], &hashes) != nil || len(hashes) != 4 {
		return fmt.Errorf("invalid guest/source identity")
	}

	if json.Unmarshal(record["guest_checksums_sha256"], &digest) != nil || !shaPattern.MatchString(digest) {
		return fmt.Errorf("invalid guest checksums digest")
	}

	if err := checkDigest(filepath.Join(dir, "guest-checksums.txt"), digest); err != nil {
		return err
	}

	expected := []string{
		guest + "  ghcr.io/albertsko/sbxr-guest:v" + version,
		source + "  ghcr.io/albertsko/sbxr-guest:v" + version + "-source",
	}

	for _, arch := range []string{"amd64", "arm64"} {
		for _, file := range []string{"kernel", "root.ext4"} {
			name := "linux-" + arch + "/" + file
			if !shaPattern.MatchString(hashes[name]) {
				return fmt.Errorf("invalid guest raw hash: %s", name)
			}

			expected = append(expected, hashes[name]+"  "+name)
		}
	}

	lines, err := readLines(filepath.Join(dir, "guest-checksums.txt"))
	if err != nil {
		return err
	}

	slices.Sort(expected)
	slices.Sort(lines)

	if !slices.Equal(lines, expected) {
		return fmt.Errorf("guest checksums do not match candidate binding")
	}

	return nil
}

func checkFormula(dir, version, digest string) error {
	lines, err := readLines(filepath.Join(dir, "sbxr.rb"))
	if err != nil {
		return err
	}

	url := "https://github.com/albertsko/sbxr/releases/download/v" + version + "/" + archiveNames(version)[0]
	for field, value := range map[string]string{"url": url, "sha256": digest, "version": version} {
		var matches []string

		for _, line := range lines {
			if strings.HasPrefix(line, "  "+field+" ") {
				matches = append(matches, line)
			}
		}

		if !slices.Equal(matches, []string{fmt.Sprintf("  %s %q", field, value)}) {
			return fmt.Errorf("unexpected formula %s", field)
		}
	}

	return nil
}

func archiveNames(version string) []string {
	names := make([]string, 0, 3)
	for _, target := range []string{"darwin_arm64", "linux_amd64", "linux_arm64"} {
		names = append(names, "sbxr_"+version+"_"+target+".tar.gz")
	}

	return names
}

func checkChecksums(dir string, archives map[string]string) error {
	lines, err := readLines(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		return err
	}

	expected := make([]string, 0, len(archives))
	for name, digest := range archives {
		expected = append(expected, digest+"  "+name)
	}

	slices.Sort(expected)
	slices.Sort(lines)

	if !slices.Equal(lines, expected) {
		return fmt.Errorf("checksums.txt: checksum list mismatch")
	}

	return nil
}

func checkDigest(path, want string) error {
	got, err := fileDigest(path)
	if err != nil {
		return err
	}

	if got != want {
		return fmt.Errorf("digest mismatch: %s", path)
	}

	return nil
}

func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = file.Close() }() // Read-only close cannot affect the digest.

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("digest %s: %w", path, err)
	}

	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func readText(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}

	if !utf8.Valid(data) {
		return "", fmt.Errorf("%s: invalid UTF-8", path)
	}

	return string(data), nil
}

func readJSON(path string, value any) error {
	text, err := readText(path)
	if err != nil {
		return err
	}

	if err := json.Unmarshal([]byte(text), value); err != nil { // NaN/Infinity are rejected on purpose.
		return fmt.Errorf("%s: %w", path, err)
	}

	return nil
}

func readRecord(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	data, err = decodeJSONBytes(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	return nil
}

func decodeJSONBytes(data []byte) ([]byte, error) {
	width := 1

	var order binary.ByteOrder = binary.BigEndian

	switch {
	case bytes.HasPrefix(data, []byte{0, 0, 0xfe, 0xff}):
		width, data = 4, data[4:]
	case bytes.HasPrefix(data, []byte{0xff, 0xfe, 0, 0}):
		width, order, data = 4, binary.LittleEndian, data[4:]
	case bytes.HasPrefix(data, []byte{0xfe, 0xff}):
		width, data = 2, data[2:]
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}):
		width, order, data = 2, binary.LittleEndian, data[2:]
	case len(data) >= 4 && data[0] == 0 && data[1] == 0:
		width = 4
	case len(data) >= 4 && data[1] == 0 && data[2] == 0:
		width, order = 4, binary.LittleEndian
	case len(data) >= 2 && data[0] == 0:
		width = 2
	case len(data) >= 2 && data[1] == 0:
		width, order = 2, binary.LittleEndian
	default:
		data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	}

	if len(data)%width != 0 {
		return nil, fmt.Errorf("invalid JSON encoding")
	}

	if width == 1 {
		if !utf8.Valid(data) {
			return nil, fmt.Errorf("invalid UTF-8")
		}

		return data, nil
	}

	var (
		decoded []byte
		units   []uint16
	)

	for offset := 0; offset < len(data); offset += width {
		if width == 2 {
			units = append(units, order.Uint16(data[offset:]))
			continue
		}

		char := order.Uint32(data[offset:])
		if char > utf8.MaxRune {
			return nil, fmt.Errorf("invalid UTF-32")
		}

		decoded = utf8.AppendRune(decoded, rune(char))
	}

	if width == 2 {
		for _, char := range utf16.Decode(units) {
			decoded = utf8.AppendRune(decoded, char)
		}
	}

	return decoded, nil
}

func readLines(path string) ([]string, error) {
	text, err := readText(path)
	if err != nil {
		return nil, err
	}

	text = strings.ReplaceAll(text, "\r\n", "\n")

	var lines []string

	start := 0

	for index, char := range text {
		if strings.ContainsRune("\n\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029", char) {
			lines = append(lines, text[start:index])
			start = index + utf8.RuneLen(char)
		}
	}

	if start < len(text) {
		lines = append(lines, text[start:])
	}

	return lines, nil
}
