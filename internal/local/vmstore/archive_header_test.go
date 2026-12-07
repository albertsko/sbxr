package vmstore

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"testing"
)

func archiveHeaderFixture(t *testing.T, name string, size int64, format tar.Format) []byte {
	t.Helper()

	var buf bytes.Buffer

	writer := tar.NewWriter(&buf)
	if err := writer.WriteHeader(
		&tar.Header{Name: name, Size: size, Mode: 0o600, Typeflag: tar.TypeReg, Format: format},
	); err != nil {
		t.Fatal(err)
	}

	return bytes.Clone(buf.Bytes()[:512])
}

func archiveHeaderChecksum(block []byte) {
	for i := 148; i < 156; i++ {
		block[i] = ' '
	}

	sum := 0
	for _, value := range block {
		sum += int(value)
	}

	copy(block[148:156], fmt.Sprintf("%06o\x00 ", sum))
}

func TestArchiveHeaders(t *testing.T) {
	t.Parallel()

	for _, format := range []tar.Format{tar.FormatUSTAR, tar.FormatGNU} {
		for _, name := range []string{archiveConfigName, archiveDiskName, archiveManifestName} {
			t.Run(fmt.Sprintf("%s/%s", format, name), func(t *testing.T) {
				t.Parallel()
				reader := bytes.NewReader(append(archiveHeaderFixture(t, name, 1, format), 'x'))

				header, err := readArchiveHeader(reader)
				if err != nil {
					t.Fatal(err)
				}

				if header.Name != name || header.Size != 1 || reader.Len() != 1 {
					t.Fatalf("header = %+v, remaining = %d", header, reader.Len())
				}
			})
		}
	}

	t.Run("GNU base256 64 GiB", func(t *testing.T) {
		t.Parallel()

		header, err := readArchiveHeader(
			bytes.NewReader(archiveHeaderFixture(t, archiveDiskName, 64<<30, tar.FormatGNU)),
		)
		if err != nil {
			t.Fatal(err)
		}

		if header.Size != 64<<30 {
			t.Fatalf("size = %d", header.Size)
		}
	})
	t.Run("legacy regular flag", func(t *testing.T) {
		t.Parallel()
		block := archiveHeaderFixture(t, archiveDiskName, 1, tar.FormatUSTAR)
		block[156] = 0
		archiveHeaderChecksum(block)

		if _, err := readArchiveHeader(bytes.NewReader(block)); err != nil {
			t.Fatal(err)
		}
	})

	for _, name := range []string{"../disk.raw", "./disk.raw", "/disk.raw", "dir/disk.raw", "other", "disk.raw/"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			block := archiveHeaderFixture(t, archiveDiskName, 1, tar.FormatGNU)
			clear(block[:100])
			copy(block, name)
			archiveHeaderChecksum(block)

			if _, err := readArchiveHeader(bytes.NewReader(block)); err == nil {
				t.Fatal("accepted forbidden name")
			}
		})
	}

	for _, flag := range []byte{
		tar.TypeDir, tar.TypeSymlink, tar.TypeLink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo,
		tar.TypeGNUSparse, tar.TypeGNULongName, tar.TypeGNULongLink, tar.TypeXHeader, tar.TypeXGlobalHeader, 'Z',
	} {
		t.Run(fmt.Sprintf("type %c", flag), func(t *testing.T) {
			t.Parallel()
			block := archiveHeaderFixture(t, archiveDiskName, 1, tar.FormatGNU)
			block[156] = flag
			archiveHeaderChecksum(block)
			// A dangling extension and one followed by a valid member must both fail.
			for _, data := range [][]byte{
				block, append(bytes.Clone(block), archiveHeaderFixture(t, archiveDiskName, 1, tar.FormatGNU)...),
			} {
				if _, err := readArchiveHeader(bytes.NewReader(data)); err == nil || errors.Is(err, io.EOF) {
					t.Fatalf("forbidden header: %v", err)
				}
			}
		})
	}

	for _, tc := range []struct {
		name  string
		size  int64
		valid bool
	}{
		{"zero", 0, false},
		{"negative", -1, false},
		{"disk limit", 1 << 40, true},
		{"disk over limit", 1<<40 + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			block := archiveHeaderFixture(t, archiveDiskName, max(tc.size, 0), tar.FormatGNU)
			if tc.size < 0 {
				for i := 124; i < 136; i++ {
					block[i] = 0xff
				}

				archiveHeaderChecksum(block)
			}

			_, err := readArchiveHeader(bytes.NewReader(block))
			if (err == nil) != tc.valid {
				t.Fatalf("header error = %v; valid = %v", err, tc.valid)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		limit int64
	}{{archiveConfigName, 1 << 20}, {archiveManifestName, 1 << 16}} {
		for _, delta := range []int64{0, 1} {
			t.Run(fmt.Sprintf("%s limit+%d", tc.name, delta), func(t *testing.T) {
				t.Parallel()

				_, err := readArchiveHeader(
					bytes.NewReader(archiveHeaderFixture(t, tc.name, tc.limit+delta, tar.FormatGNU)),
				)
				if (err == nil) != (delta == 0) {
					t.Fatalf("header error = %v", err)
				}
			})
		}
	}

	for _, tc := range []struct {
		name string
		data []byte
		eof  bool
	}{
		{"bare EOF", nil, false},
		{"partial block", make([]byte, 511), false},
		{"one zero block", make([]byte, 512), false},
		{"partial second zero block", make([]byte, 1023), false},
		{"terminator", make([]byte, 1024), true},
		{"nonzero second block", append(
			make([]byte, 512), archiveHeaderFixture(t, archiveDiskName, 1, tar.FormatGNU)...), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := readArchiveHeader(bytes.NewReader(tc.data))
			if err == nil || errors.Is(err, io.EOF) != tc.eof {
				t.Fatalf("terminator error = %v; want EOF = %v", err, tc.eof)
			}

			if len(tc.data) < 1024 && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("truncated block error = %v, want unexpected EOF", err)
			}
		})
	}

	t.Run("checksum", func(t *testing.T) {
		t.Parallel()
		block := archiveHeaderFixture(t, archiveDiskName, 1, tar.FormatGNU)

		block[153] ^= 1
		if _, err := readArchiveHeader(bytes.NewReader(block)); err == nil {
			t.Fatal("accepted bad checksum")
		}
	})
	t.Run("link target", func(t *testing.T) {
		t.Parallel()
		block := archiveHeaderFixture(t, archiveDiskName, 1, tar.FormatGNU)
		copy(block[157:], "target")
		archiveHeaderChecksum(block)

		if _, err := readArchiveHeader(bytes.NewReader(block)); err == nil {
			t.Fatal("accepted link target")
		}
	})
	t.Run("V7", func(t *testing.T) {
		t.Parallel()
		block := archiveHeaderFixture(t, archiveDiskName, 1, tar.FormatUSTAR)
		clear(block[257:265])
		archiveHeaderChecksum(block)

		if _, err := readArchiveHeader(bytes.NewReader(block)); err == nil {
			t.Fatal("accepted V7 format")
		}
	})
}
