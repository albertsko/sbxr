package vmstore

import (
	"archive/tar"
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

func smallArchive(tb testing.TB) []byte {
	tb.Helper()

	var raw bytes.Buffer

	w := tar.NewWriter(&raw)
	for _, name := range []string{archiveConfigName, archiveDiskName, archiveManifestName} {
		if err := w.WriteHeader(
			&tar.Header{Name: name, Size: 1, Typeflag: tar.TypeReg, Format: tar.FormatGNU},
		); err != nil {
			tb.Fatal(err)
		}

		if _, err := w.Write([]byte{'x'}); err != nil {
			tb.Fatal(err)
		}
	}

	if err := w.Close(); err != nil {
		tb.Fatal(err)
	}

	return raw.Bytes()
}

func compressArchive(tb testing.TB, data []byte) []byte {
	tb.Helper()

	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(true))
	if err != nil {
		tb.Fatal(err)
	}
	defer encoder.Close()

	return encoder.EncodeAll(data, nil)
}

func TestArchiveRejectsMalformed(t *testing.T) {
	t.Parallel()
	base := smallArchive(t)

	cases := map[string][]byte{
		"missing":           append(bytes.Clone(base[:2048]), make([]byte, 1024)...),
		"duplicate member":  append(bytes.Clone(base[:1024]), base...),
		"second tar":        append(bytes.Clone(base), base...),
		"header truncated":  base[:511],
		"payload truncated": base[:512],
		"padding truncated": base[:1023],
		"end truncated":     base[:len(base)-1],
	}

	for i, member := range []string{archiveConfigName, archiveDiskName, archiveManifestName} {
		offset := i * 1024
		cases["missing "+member] = append(bytes.Clone(base[:offset]), base[offset+1024:]...)
		duplicate := append(bytes.Clone(base[:offset]), base[offset:offset+1024]...)
		cases["duplicate "+member] = append(duplicate, base[offset:]...)
	}

	for _, name := range []string{"../outside", "/outside", "extra"} {
		data := bytes.Clone(base)
		clear(data[:100])
		copy(data, name)
		archiveHeaderChecksum(data[:512])
		cases[name] = data
	}

	for _, flag := range []byte{
		tar.TypeSymlink, tar.TypeLink, tar.TypeXHeader, tar.TypeXGlobalHeader,
		tar.TypeGNULongName, tar.TypeGNULongLink,
	} {
		for _, offset := range []int{0, 1024, 3072} {
			header := bytes.Clone(base[:512])
			header[156] = flag
			copy(header[157:], "../outside")
			archiveHeaderChecksum(header)
			data := append(bytes.Clone(base[:offset]), header...)
			data = append(data, base[offset:]...)
			cases[fmt.Sprintf("type %c at %d", flag, offset)] = data
		}
	}

	for _, name := range []string{archiveManifestName, archiveConfigName, archiveDiskName} {
		limit := int64(archiveDiskLimit)
		if name == archiveConfigName {
			limit = archiveConfigLimit
		}

		if name == archiveManifestName {
			limit = archiveManifestLimit
		}

		cases[name+" oversized"] = archiveHeaderFixture(t, name, limit+1, tar.FormatGNU)
	}

	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assertRejectedArchive(t, compressArchive(t, raw), "")
		})
	}

	encoded := compressArchive(t, base)
	t.Run("truncated zstd footer", func(t *testing.T) {
		t.Parallel()
		assertRejectedArchive(t, encoded[:len(encoded)-1], "")
	})
	t.Run("zstd error after tar EOF", func(t *testing.T) {
		t.Parallel()
		assertRejectedArchive(t, append(bytes.Clone(encoded), 0x28, 0xb5, 0x2f, 0xfd), "")
	})
	t.Run("oversized window", func(t *testing.T) {
		t.Parallel()
		// A non-single-segment frame requests a 16 MiB window before any payload.
		assertRejectedArchive(t, []byte{0x28, 0xb5, 0x2f, 0xfd, 0, 0x70, 1, 0, 0}, "window")
	})
}

func assertRejectedArchive(t *testing.T, encoded []byte, message string) {
	t.Helper()

	disk, err := os.Create(filepath.Join(t.TempDir(), "disk"))
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()

	if _, err := readImportArchive(t.Context(), bytes.NewReader(encoded), disk); err == nil {
		t.Fatal("malformed stream reached semantic verification")
	}

	assertRejectedImport(t, encoded, message)
}

func assertRejectedImport(t *testing.T, encoded []byte, message string) {
	t.Helper()
	root := t.TempDir()

	filename := filepath.Join(root, "archive.zst")
	if err := os.WriteFile(filename, encoded, 0o600); err != nil {
		t.Fatal(err)
	}

	s := importStore(t)
	lock, err := s.Lock(archiveTargetName)
	if err != nil {
		t.Fatal(err)
	}

	lock.Close()

	if err := os.Mkdir(filepath.Join(s.State, "vms"), 0o700); err != nil {
		t.Fatal(err)
	}

	outside := filepath.Join(s.State, "vms", "outside")
	if err := os.WriteFile(outside, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := s.Import(t.Context(), filename, archiveTargetName)

	var verification *archiveVerificationError
	if !errors.As(err, &verification) {
		t.Fatalf("expected archive verification failure: %v", err)
	}

	if result.Published || len(result.DroppedHosts) != 0 || !strings.Contains(verification.cause.Error(), message) {
		t.Fatalf("unsafe archive: result=%+v error=%v, want %q", result, err, message)
	}

	assertImportAbsent(t, s, archiveTargetName)

	for path, want := range map[string][]byte{filename: encoded, outside: []byte("sentinel")} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("input or outside bytes changed: %s: %v", path, err)
		}
	}

	lock, err = s.Lock(archiveTargetName)
	if err != nil {
		t.Fatalf("rejection retained lock: %v", err)
	}

	lock.Close()
}

func TestArchiveRejectsIndependentCorruption(t *testing.T) {
	t.Parallel()
	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)

	encoded, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}

	for _, member := range []string{archiveConfigName, archiveDiskName, archiveManifestName} {
		t.Run(member, func(t *testing.T) {
			t.Parallel()

			decoder, err := zstd.NewReader(bytes.NewReader(encoded), zstd.WithDecoderConcurrency(1))
			if err != nil {
				t.Fatal(err)
			}
			defer decoder.Close()

			var corrupted bytes.Buffer

			encoder, err := zstd.NewWriter(&corrupted, zstd.WithEncoderConcurrency(1))
			if err != nil {
				t.Fatal(err)
			}

			reader, writer := tar.NewReader(decoder), tar.NewWriter(encoder)
			for {
				header, err := reader.Next()
				if errors.Is(err, io.EOF) {
					break
				}

				if err != nil {
					t.Fatal(err)
				}

				if err := writer.WriteHeader(header); err != nil {
					t.Fatal(err)
				}

				if header.Name == member {
					corruptArchiveMember(t, writer, reader, member)
				}

				if _, err := io.Copy(writer, reader); err != nil {
					t.Fatal(err)
				}
			}

			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}

			if err := encoder.Close(); err != nil {
				t.Fatal(err)
			}

			message := "digest"
			if member == archiveManifestName {
				message = "unsupported archive version"
			}

			assertRejectedImport(t, corrupted.Bytes(), message)
		})
	}

	t.Run("truncated valid archive footer", func(t *testing.T) {
		t.Parallel()
		assertRejectedArchive(t, encoded[:len(encoded)-1], "")
	})
}

func TestArchiveRejectsNonregularInput(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"directory", "fifo", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			filename := filepath.Join(t.TempDir(), "archive")

			switch kind {
			case "directory":
				if err := os.Mkdir(filename, 0o700); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := unix.Mkfifo(filename, 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink("absent", filename); err != nil {
					t.Fatal(err)
				}
			}

			s := importStore(t)

			result, err := s.Import(t.Context(), filename, archiveTargetName)
			if err == nil || result.Published {
				t.Fatalf("nonregular input: %+v %v", result, err)
			}

			assertImportAbsent(t, s, archiveTargetName)
		})
	}
}

func TestArchiveManifestSizeBoundaries(t *testing.T) {
	t.Parallel()

	for _, member := range []string{archiveConfigName, archiveDiskName} {
		limit := int64(archiveDiskLimit)
		if member == archiveConfigName {
			limit = archiveConfigLimit
		}

		for _, size := range []int64{-1, 0, 1, limit, limit + 1} {
			t.Run(fmt.Sprintf("%s/%d", member, size), func(t *testing.T) {
				t.Parallel()

				file := archiveFile{Size: 1, SHA256: "sha256:" + strings.Repeat("a", 64)}

				manifest := archiveManifest{Version: 1, BootABI: 1, Arch: runtime.GOARCH, Config: file, Disk: file}
				if member == archiveConfigName {
					manifest.Config.Size = size
				} else {
					manifest.Disk.Size = size
				}

				data, err := json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}

				_, err = decodeManifest(data, runtime.GOARCH)
				if (err == nil) != (size > 0 && size <= limit) {
					t.Fatalf("size %d: %v", size, err)
				}
			})
		}
	}
}

func TestArchiveExportPreRenameIOFailure(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}

	s := archiveSource(t)

	root := t.TempDir()
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	filename := filepath.Join(root, "archive.zst")
	if err := s.Export(t.Context(), "source", filename); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("pre-rename I/O failure: %v", err)
	}

	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed export left files: %v %v", entries, err)
	}

	lock, err := s.Lock("source")
	if err != nil {
		t.Fatalf("I/O failure retained lock: %v", err)
	}

	lock.Close()
}

func corruptArchiveMember(t *testing.T, writer io.Writer, reader io.Reader, member string) {
	t.Helper()

	if member == archiveDiskName {
		var first [1]byte
		if _, err := io.ReadFull(reader, first[:]); err != nil {
			t.Fatal(err)
		}

		first[0] ^= 1
		if _, err := writer.Write(first[:]); err != nil {
			t.Fatal(err)
		}

		return
	}

	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	old, replacement := []byte(`"cpus":3`), []byte(`"cpus":4`)
	if member == archiveManifestName {
		old, replacement = []byte(`"version":1`), []byte(`"version":2`)
	}

	changed := bytes.Replace(data, old, replacement, 1)
	if bytes.Equal(changed, data) {
		t.Fatal("corruption fixture did not change")
	}

	if _, err := writer.Write(changed); err != nil {
		t.Fatal(err)
	}
}

func TestImportVerificationErrorIdentity(t *testing.T) {
	t.Parallel()

	filename := filepath.Join(t.TempDir(), "window.zst")
	if err := os.WriteFile(filename, []byte{0x28, 0xb5, 0x2f, 0xfd, 0, 0x70, 1, 0, 0}, 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := importStore(t).Import(t.Context(), filename, archiveTargetName)
	if !errors.Is(err, zstd.ErrWindowSizeExceeded) || result.Published {
		t.Fatalf("lost decompressor sentinel: %+v %v", result, err)
	}

	if got := err.Error(); got != "import VM: read archive stream failed" {
		t.Fatalf("public verification message=%q", got)
	}
}
