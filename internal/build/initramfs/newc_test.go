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

const (
	initName   = "init"
	crunName   = "crun"
	mke2fsName = "mke2fs"
)

func TestArchiveReproducible(t *testing.T) {
	t.Parallel()

	data := elfFixture()

	init := filepath.Join(t.TempDir(), "init")
	if err := os.WriteFile(init, data, 0o755); err != nil {
		t.Fatal(err)
	}

	var first, second bytes.Buffer
	for _, out := range []*bytes.Buffer{&first, &second} {
		if err := Write(out, init, init, init, nil); err != nil {
			t.Fatal(err)
		}
	}

	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("archive is not reproducible")
	}

	archive := first.Bytes()

	offset := 0
	for _, name := range []string{initName, crunName, mke2fsName} {
		offset += assertRecord(t, archive[offset:], name, 0o100755, data)
	}

	offset += assertEarlyDevices(t, archive[offset:])

	offset += assertRecord(t, archive[offset:], "mozilla.pem", 0o100444, nil)

	offset += assertRecord(t, archive[offset:], "TRAILER!!!", 0, nil)
	if offset != len(archive) {
		t.Fatal("data follows terminator")
	}
}

func assertRecord(t *testing.T, archive []byte, name string, mode uint64, data []byte) int {
	t.Helper()
	return assertRecordMetadata(t, archive, name, mode, data, 0, 0, 1)
}

func assertRecordMetadata(
	t *testing.T,
	archive []byte,
	name string,
	mode uint64,
	data []byte,
	major, minor, links uint64,
) int {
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

	want := []uint64{mode, 0, 0, links, 0, uint64(len(data)), 0, 0, major, minor, uint64(len(name) + 1), 0}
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

	data := elfFixture()
	binary.LittleEndian.PutUint64(data[32:], 64)
	binary.LittleEndian.PutUint16(data[54:], 56)
	binary.LittleEndian.PutUint16(data[56:], 1)

	if _, ok := staticELF(data); !ok {
		t.Fatal("rejected static ELF")
	}

	binary.LittleEndian.PutUint32(data[64:], 3)

	if _, ok := staticELF(data); ok {
		t.Fatal("accepted PT_INTERP")
	}

	if _, ok := staticELF(data[:65]); ok {
		t.Fatal("accepted truncated program header")
	}
}

func TestArchiveWriteError(t *testing.T) {
	t.Parallel()

	init := filepath.Join(t.TempDir(), "init")
	if err := os.WriteFile(init, elfFixture(), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := Write(failingWriter{}, init, init, init, nil); !errors.Is(err, io.ErrClosedPipe) {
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
		if _, ok := staticELF(data); ok {
			t.Fatal("accepted invalid static 64-bit ELF")
		}

		init := filepath.Join(t.TempDir(), "init")
		if err := os.WriteFile(init, data, 0o755); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		if err := Write(&out, init, init, init, nil); err == nil || out.Len() != 0 {
			t.Fatal("invalid input wrote archive bytes", err)
		}
	}
}

func TestArchiveIncludesStaticTools(t *testing.T) {
	t.Parallel()

	names := []string{initName, crunName, mke2fsName}
	paths := make([]string, 3)
	contents := make([][]byte, 3)
	directory := t.TempDir()

	for i, name := range names {
		contents[i] = elfFixture()
		contents[i][120] = byte(i + 1)

		paths[i] = filepath.Join(directory, name)
		if err := os.WriteFile(paths[i], contents[i], 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := Write(&out, paths[0], paths[1], paths[2], nil); err != nil {
		t.Fatal(err)
	}

	archive := out.Bytes()
	for i, name := range names {
		archive = archive[assertRecord(t, archive, name, 0o100755, contents[i]):]
	}

	archive = archive[assertEarlyDevices(t, archive):]
	archive = archive[assertRecord(t, archive, "mozilla.pem", 0o100444, nil):]
	assertRecord(t, archive, "TRAILER!!!", 0, nil)
}

func elfFixture() []byte {
	data := make([]byte, 128)
	copy(data, "\x7fELF\x02\x01\x01")
	binary.LittleEndian.PutUint16(data[16:], 2)
	binary.LittleEndian.PutUint16(data[18:], 183)
	binary.LittleEndian.PutUint32(data[20:], 1)
	binary.LittleEndian.PutUint64(data[32:], 64)
	binary.LittleEndian.PutUint16(data[52:], 64)
	binary.LittleEndian.PutUint16(data[54:], 56)
	binary.LittleEndian.PutUint16(data[56:], 1)
	binary.LittleEndian.PutUint32(data[64:], 1)
	binary.LittleEndian.PutUint64(data[24:], 4096)
	binary.LittleEndian.PutUint32(data[68:], 5)
	binary.LittleEndian.PutUint64(data[72:], 120)
	binary.LittleEndian.PutUint64(data[80:], 4096)
	binary.LittleEndian.PutUint64(data[96:], 8)
	binary.LittleEndian.PutUint64(data[104:], 8)

	return data
}

func TestArchiveRejectsInvalidTools(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"dynamic", "foreign", "unsupported", "truncated"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			data := elfFixture()
			dir := t.TempDir()
			init := filepath.Join(dir, "init")
			crun := filepath.Join(dir, "crun")

			if err := os.WriteFile(init, data, 0o755); err != nil {
				t.Fatal(err)
			}

			switch kind {
			case "dynamic":
				binary.LittleEndian.PutUint32(data[64:], 2)
			case "foreign":
				binary.LittleEndian.PutUint16(data[18:], 62)
			case "unsupported":
				binary.LittleEndian.PutUint16(data[18:], 243)
			case "truncated":
				data = data[:68]
			}

			if err := os.WriteFile(crun, data, 0o755); err != nil {
				t.Fatal(err)
			}

			var out bytes.Buffer
			if err := Write(&out, init, crun, init, nil); err == nil || out.Len() != 0 {
				t.Fatal("invalid tool accepted")
			}
		})
	}
}

func TestArchiveRejectsMissingExecutableEntry(t *testing.T) {
	t.Parallel()

	data := elfFixture()
	binary.LittleEndian.PutUint32(data[68:], 4)

	filename := filepath.Join(t.TempDir(), "init")
	if err := os.WriteFile(filename, data, 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Write(&out, filename, filename, filename, nil); err == nil || out.Len() != 0 {
		t.Fatal("ELF without executable entry accepted")
	}
}

func TestArchiveRejectsEntryOutsideLoadMemory(t *testing.T) {
	t.Parallel()

	data := elfFixture()
	binary.LittleEndian.PutUint64(data[104:], 0)

	filename := filepath.Join(t.TempDir(), "init")
	if err := os.WriteFile(filename, data, 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Write(&out, filename, filename, filename, nil); err == nil || out.Len() != 0 {
		t.Fatal("ELF entry outside load memory accepted")
	}
}

func TestArchiveEarlyDeviceNodes(t *testing.T) {
	t.Parallel()

	data := elfFixture()

	executable := filepath.Join(t.TempDir(), "init")
	if err := os.WriteFile(executable, data, 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Write(&out, executable, executable, executable, nil); err != nil {
		t.Fatal(err)
	}

	archive := out.Bytes()
	for _, name := range []string{initName, crunName, mke2fsName} {
		archive = archive[assertRecord(t, archive, name, 0o100755, data):]
	}

	archive = archive[assertEarlyDevices(t, archive):]
	archive = archive[assertRecord(t, archive, "mozilla.pem", 0o100444, nil):]
	assertRecord(t, archive, "TRAILER!!!", 0, nil)
}

func assertEarlyDevices(t *testing.T, archive []byte) int {
	t.Helper()
	offset := assertRecordMetadata(t, archive, "dev", 0o040755, nil, 0, 0, 2)
	offset += assertRecordMetadata(t, archive[offset:], "dev/console", 0o020600, nil, 5, 1, 1)
	offset += assertRecordMetadata(t, archive[offset:], "dev/null", 0o020666, nil, 1, 3, 1)

	return offset
}

func TestArchiveContainsRoots(t *testing.T) {
	t.Parallel()

	roots, err := os.ReadFile("../../host/roots/mozilla.pem")
	if err != nil {
		t.Fatal(err)
	}

	executable := filepath.Join(t.TempDir(), "init")

	data := elfFixture()
	if err := os.WriteFile(executable, data, 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Write(&out, executable, executable, executable, roots); err != nil {
		t.Fatal(err)
	}

	archive := out.Bytes()
	for _, name := range []string{initName, crunName, mke2fsName} {
		archive = archive[assertRecord(t, archive, name, 0o100755, data):]
	}

	archive = archive[assertEarlyDevices(t, archive):]
	assertRecord(t, archive, "mozilla.pem", 0o100444, roots)
}
