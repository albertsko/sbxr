package vmstore

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/klauspost/compress/zstd"
)

func TestImportArchiveStream(t *testing.T) {
	const (
		duplicateMember = "duplicate member"
		multipleFrames  = "multiple frames"
		extensionKind   = "extension"
		oversizedKind   = "oversized"
		extraFrame      = "extra frame"
	)

	t.Parallel()

	var raw bytes.Buffer

	writer := tar.NewWriter(&raw)
	for _, member := range []struct{ name, data string }{
		{archiveConfigName, "{}"}, {archiveDiskName, "x"}, {archiveManifestName, "{}"},
	} {
		if err := writer.WriteHeader(
			&tar.Header{Name: member.name, Size: int64(len(member.data)), Mode: 0o600, Typeflag: tar.TypeReg},
		); err != nil {
			t.Fatal(err)
		}

		if _, err := io.WriteString(writer, member.data); err != nil {
			t.Fatal(err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	base := raw.Bytes()

	for _, kind := range []string{
		duplicateMember, "traversal", extensionKind, oversizedKind, "padding",
		"single end", "bad end", "missing member", "decoded trailer",
		"concatenated tar", "truncated frame", "checksum", extraFrame,
		"truncated next frame", "valid stream", multipleFrames,
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			data := bytes.Clone(base)

			switch kind {
			case duplicateMember:
				data = append(bytes.Clone(data[:3072]), data[:512]...)
			case "traversal", oversizedKind:
				var header bytes.Buffer

				w := tar.NewWriter(&header)

				h := tar.Header{Name: "../chosen", Size: 1, Typeflag: tar.TypeReg}

				if kind == oversizedKind {
					h.Name = archiveConfigName
					h.Size = archiveConfigLimit + 1
				}

				if err := w.WriteHeader(&h); err != nil {
					t.Fatal(err)
				}

				data = append(bytes.Clone(header.Bytes()), data[512:]...)
			case extensionKind:
				// archive/tar reserves extension records, so build a physical header.
				data[156] = tar.TypeXHeader
				for i := 148; i < 156; i++ {
					data[i] = ' '
				}

				sum := 0
				for _, b := range data[:512] {
					sum += int(b)
				}

				copy(data[148:156], fmt.Appendf(nil, "%06o\x00 ", sum))
			case "padding":
				data[514] = 1
			case "single end":
				data = data[:len(data)-512]
			case "bad end":
				data[len(data)-1] = 1
			case "missing member":
				data = append(bytes.Clone(data[:2048]), make([]byte, 1024)...)
			case "decoded trailer":
				data = append(data, 1)
			case "concatenated tar":
				data = append(data, base...)
			}

			var compressed bytes.Buffer

			encoder, err := zstd.NewWriter(&compressed, zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(true))
			if err != nil {
				t.Fatal(err)
			}

			first := data
			if kind == multipleFrames {
				first = data[:len(data)-512]
			}

			if _, err := encoder.Write(first); err != nil {
				t.Fatal(err)
			}

			if err := encoder.Close(); err != nil {
				t.Fatal(err)
			}

			encoded := bytes.Clone(compressed.Bytes())

			if kind == multipleFrames {
				extra, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
				if err != nil {
					t.Fatal(err)
				}

				encoded = append(encoded, extra.EncodeAll(data[len(data)-512:], nil)...)
				extra.Close()
			}

			switch kind {
			case "truncated frame":
				encoded = encoded[:len(encoded)-1]
			case "checksum":
				encoded[len(encoded)-1] ^= 1
			case extraFrame:
				extra, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
				if err != nil {
					t.Fatal(err)
				}

				encoded = append(encoded, extra.EncodeAll([]byte{1}, nil)...)
				extra.Close()
			case "truncated next frame":
				encoded = append(encoded, 0x28, 0xb5, 0x2f, 0xfd)
			}

			disk, err := os.Create(filepath.Join(t.TempDir(), "disk"))
			if err != nil {
				t.Fatal(err)
			}
			defer disk.Close()

			contents, err := readImportArchive(t.Context(), bytes.NewReader(encoded), disk)
			if kind == "valid stream" || kind == multipleFrames {
				if err != nil || contents.diskSize != 1 || string(contents.configData) != "{}" ||
					string(contents.manifestData) != "{}" ||
					contents.diskDigest != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("x"))) {
					t.Fatalf("valid stream: %+v %v", contents, err)
				}

				return
			}

			if err == nil {
				t.Fatal("unsafe archive accepted")
			}

			if kind == duplicateMember && !strings.Contains(err.Error(), "duplicate archive member") {
				t.Fatalf("duplicate payload consumed: %v", err)
			}
		})
	}
}

func TestImportConfigVerification(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(*vm.Config)
	}{
		{"different disk size", func(c *vm.Config) { c.DiskGiB = 2 }},
		{"overflow disk size", func(c *vm.Config) { c.DiskGiB = 1 << 40 }},
		{"invalid credential", func(c *vm.Config) { c.Credentials[0].Host = "*.example" }},
		{"duplicate credential", func(c *vm.Config) { c.Credentials = append(c.Credentials, c.Credentials[0]) }},
		{"invalid cpus", func(c *vm.Config) { c.CPUs = 0 }},
		{"wrong architecture", func(c *vm.Config) {
			c.Arch = archiveTestAMD64
			if runtime.GOARCH == archiveTestAMD64 {
				c.Arch = "arm64"
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := importConfig()
			tc.change(&c)

			data, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}

			digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("disk")))

			manifest, err := json.Marshal(archiveManifest{
				Version: 1, BootABI: 1, Arch: runtime.GOARCH,
				Config: archiveFile{Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))},
				Disk:   archiveFile{Size: 1 << 30, SHA256: digest},
			})
			if err != nil {
				t.Fatal(err)
			}

			if _, err := verifyImport(
				archiveContents{manifestData: manifest, configData: data, diskSize: 1 << 30, diskDigest: digest},
			); err == nil {
				t.Fatal("invalid original config accepted")
			}
		})
	}
}

func TestImportCancelsEmptyFrames(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"empty", "skippable"} {
		for _, position := range []string{"header", "trailer"} {
			t.Run(kind+"/"+position, func(t *testing.T) {
				t.Parallel()

				encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithZeroFrames(true))
				if err != nil {
					t.Fatal(err)
				}
				defer encoder.Close()

				frame := encoder.EncodeAll(nil, nil)
				if kind == "skippable" {
					frame = []byte{0x50, 0x2a, 0x4d, 0x18, 0, 0, 0, 0}
				}

				var prefix []byte

				if position == "trailer" {
					var raw bytes.Buffer

					writer := tar.NewWriter(&raw)
					for _, name := range []string{archiveConfigName, archiveManifestName, archiveDiskName} {
						if err := writer.WriteHeader(
							&tar.Header{Name: name, Size: 1, Typeflag: tar.TypeReg},
						); err != nil {
							t.Fatal(err)
						}

						if _, err := writer.Write([]byte{'x'}); err != nil {
							t.Fatal(err)
						}
					}

					if err := writer.Close(); err != nil {
						t.Fatal(err)
					}

					prefix = encoder.EncodeAll(raw.Bytes(), nil)
				}

				filename := filepath.Join(t.TempDir(), "frames.zst")

				payload := bytes.Clone(prefix)

				payload = append(payload, bytes.Repeat(frame, (2<<20)/len(frame))...)
				if err := os.WriteFile(filename, payload, 0o600); err != nil {
					t.Fatal(err)
				}

				source, err := os.Open(filename)
				if err != nil {
					t.Fatal(err)
				}
				defer source.Close()

				disk, err := os.Create(filepath.Join(t.TempDir(), "disk"))
				if err != nil {
					t.Fatal(err)
				}
				defer disk.Close()

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				input := &cancelAfterReader{source: source, remaining: len(prefix) + (1 << 20), cancel: cancel}

				_, err = readImportArchive(ctx, input, disk)
				if input.remaining > 0 {
					t.Fatal("decoder did not reach cancellation byte count")
				}

				if !errors.Is(err, context.Canceled) {
					t.Fatalf("compressed-frame cancellation: %v", err)
				}
			})
		}
	}
}

type cancelAfterReader struct {
	source    *os.File
	remaining int
	cancel    context.CancelFunc
}

func (r *cancelAfterReader) Read(data []byte) (int, error) {
	n, err := r.source.Read(data)

	r.remaining -= n
	if r.remaining <= 0 {
		r.cancel()
	}

	return n, err //nolint:wrapcheck // Preserve the real compressed file's read results.
}
