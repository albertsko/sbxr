package initramfs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestArchiveSingleInit(t *testing.T) {
	t.Parallel()

	data := append([]byte("\x7fELF\x02"), make([]byte, 60)...)

	init := filepath.Join(t.TempDir(), "init")
	if err := os.WriteFile(init, data, 0o755); err != nil {
		t.Fatal(err)
	}

	var first, second bytes.Buffer
	for _, out := range []*bytes.Buffer{&first, &second} {
		if err := Write(out, init); err != nil {
			t.Fatal(err)
		}
	}

	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("archive is not reproducible")
	}

	archive := first.Bytes()
	offset := assertRecord(t, archive, "init", 0o100755, data)

	offset += assertRecord(t, archive[offset:], "TRAILER!!!", 0, nil)
	if offset != len(archive) {
		t.Fatal("data follows terminator")
	}
}

func assertRecord(t *testing.T, archive []byte, name string, mode uint64, data []byte) int {
	t.Helper()

	if len(archive) < 110 || string(archive[:6]) != "070701" {
		t.Fatal("missing newc header")
	}

	fields := make([]uint64, 13)
	for i := range fields {
		value, err := strconv.ParseUint(string(archive[6+i*8:14+i*8]), 16, 32)
		if err != nil {
			t.Fatal(err)
		}

		fields[i] = value
	}

	want := []uint64{mode, 0, 0, 1, 0, uint64(len(data)), 0, 0, 0, 0, uint64(len(name) + 1), 0}
	for i, value := range want {
		if fields[i+1] != value {
			t.Fatalf("%s field %d = %d, want %d", name, i+1, fields[i+1], value)
		}
	}

	endName := 110 + len(name) + 1
	if string(archive[110:endName]) != name+"\x00" {
		t.Fatalf("record name = %q, want %q", archive[110:endName], name)
	}

	start := (endName + 3) &^ 3
	end := start + len(data)

	next := (end + 3) &^ 3
	if !bytes.Equal(archive[start:end], data) ||
		!bytes.Equal(archive[endName:start], make([]byte, start-endName)) ||
		!bytes.Equal(archive[end:next], make([]byte, next-end)) {
		t.Fatal("payload or padding differs")
	}

	return next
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

func TestArchiveWriteError(t *testing.T) {
	t.Parallel()

	init := filepath.Join(t.TempDir(), "init")
	if err := os.WriteFile(init, append([]byte("\x7fELF\x02"), make([]byte, 59)...), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := Write(failingWriter{}, init); !errors.Is(err, io.ErrClosedPipe) {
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

		init := filepath.Join(t.TempDir(), "init")
		if err := os.WriteFile(init, data, 0o755); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		if err := Write(&out, init); err == nil || out.Len() != 0 {
			t.Fatal("invalid input wrote archive bytes", err)
		}
	}
}
