package proto

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestExecEOFLeavesOutputOpen(t *testing.T) {
	t.Parallel()
	// EOF is a frame, not transport EOF: output and exit remain readable.
	wire := bytes.NewBuffer(
		[]byte{
			2,
			0,
			0,
			0,
			0,
			3,
			0,
			0,
			0,
			3,
			'a',
			'b',
			'c',
			4,
			0,
			0,
			0,
			4,
			'd',
			'o',
			'n',
			'e',
			6,
			0,
			0,
			0,
			4,
			0,
			0,
			0,
			7,
		},
	)
	for _, want := range []ExecFrame{
		{Type: 2, Data: nil},
		{Type: 3, Data: []byte("abc")},
		{Type: 4, Data: []byte("done")},
		{Type: 6, Data: []byte{0, 0, 0, 7}},
	} {
		got, err := ReadExecFrame(wire)
		if err != nil || got.Type != want.Type || !bytes.Equal(got.Data, want.Data) {
			t.Fatalf("frame = %#v, %v; want %#v", got, err, want)
		}
	}
}

func TestExecRejectsOversizedFrame(t *testing.T) {
	t.Parallel()

	wire := bytes.NewReader([]byte{1, 0, 1, 0, 1})

	_, err := ReadExecFrame(wire)
	if err == nil || !strings.Contains(err.Error(), "length") {
		t.Fatalf("oversized frame: %v", err)
	}
}

func TestExecRejectsInvalidLengths(t *testing.T) {
	t.Parallel()

	for _, wire := range [][]byte{{5, 0, 0, 0, 3, 0, 24, 0}, {2, 0, 0, 0, 1, 0}, {6, 0, 0, 0, 0}, {8, 0, 0, 0, 0}} {
		if _, err := ReadExecFrame(bytes.NewReader(wire)); err == nil {
			t.Fatalf("accepted invalid frame %v", wire)
		}
	}
}

type shortExecWriter struct{ bytes.Buffer }

func (w *shortExecWriter) Write(data []byte) (int, error) {
	n, err := w.Buffer.Write(data[:min(len(data), 2)])
	if err != nil {
		return n, fmt.Errorf("write short frame: %w", err)
	}

	return n, nil
}

func TestExecShortWrites(t *testing.T) {
	t.Parallel()

	writer := new(shortExecWriter)
	if err := WriteExecFrame(writer, ExecFrame{Type: 1, Data: []byte("abc")}); err != nil {
		t.Fatal(err)
	}

	if want := []byte{1, 0, 0, 0, 3, 'a', 'b', 'c'}; !bytes.Equal(writer.Bytes(), want) {
		t.Fatalf("wire = %v, want %v", writer.Bytes(), want)
	}
}

func TestExecRejectsInvalidDiagnostic(t *testing.T) {
	t.Parallel()

	if _, err := ReadExecFrame(bytes.NewReader([]byte{7, 0, 0, 0, 1, 0xff})); err == nil {
		t.Fatal("accepted invalid UTF-8 diagnostic")
	}
}

func TestExecRequestValidation(t *testing.T) {
	t.Parallel()

	for _, request := range []ExecRequest{
		{},
		{Argv: []string{""}},
		{Argv: []string{"a\x00b"}},
		{Argv: []string{"/command"}, TTY: true},
		{Argv: []string{"/shell"}, Rows: 24, Cols: 80},
		{Argv: []string{"/bin/sh"}, Shell: true},
	} {
		if err := request.Validate(); err == nil {
			t.Fatalf("accepted invalid request: %#v", request)
		}
	}
}
