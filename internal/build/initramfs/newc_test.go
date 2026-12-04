package initramfs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"testing"
)

func TestArchiveGolden(t *testing.T) {
	t.Parallel()

	busybox := append([]byte("\x7fELF\x02"), make([]byte, 59)...)

	var first, second bytes.Buffer
	for _, out := range []*bytes.Buffer{&first, &second} {
		if err := writeArchive(out, busybox, []byte("#!/bin/sh\nexec /bin/sh\n"), []string{"sh"}, 42); err != nil {
			t.Fatal(err)
		}
	}

	want, err := os.ReadFile("testdata/initramfs.golden")
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(first.Bytes(), want) || !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("archive differs from Python golden or is not reproducible")
	}
}

func TestStaticELFProgramHeaders(t *testing.T) {
	t.Parallel()

	data := append([]byte("\x7fELF\x02"), make([]byte, 63)...)
	binary.LittleEndian.PutUint64(data[32:], 64)
	binary.LittleEndian.PutUint16(data[54:], 4)
	binary.LittleEndian.PutUint16(data[56:], 1)

	if !staticELF(data) {
		t.Fatal("rejected static ELF")
	}

	binary.LittleEndian.PutUint32(data[64:], 3)

	if staticELF(data) {
		t.Fatal("accepted PT_INTERP")
	}

	if staticELF(data[:65]) {
		t.Fatal("accepted truncated program header")
	}
}

func TestArchiveDeduplicatesApplets(t *testing.T) {
	t.Parallel()

	var first, second bytes.Buffer
	if err := writeArchive(&first, nil, nil, []string{"busybox", "sh", "sh"}, 42); err != nil {
		t.Fatal(err)
	}

	if err := writeArchive(&second, nil, nil, []string{"sh"}, 42); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("applet membership is not set-based")
	}

	if err := writeArchive(failingWriter{}, nil, nil, nil, 42); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("did not propagate writer failure", err)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

func TestRejectInvalidELF(t *testing.T) {
	t.Parallel()

	for _, data := range [][]byte{nil, []byte("not ELF"), append([]byte("\x7fELF\x01"), make([]byte, 59)...)} {
		if staticELF(data) {
			t.Fatal("accepted invalid static 64-bit ELF")
		}
	}
}
