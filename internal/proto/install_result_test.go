package proto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestInstallFailureFrame(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer
	if err := WriteInstallResult(&wire, errors.New("bad layer")); err != nil {
		t.Fatal(err)
	}

	want := []byte("SBXR-ER\n\x00\x00\x00\x09bad layer")
	if !bytes.Equal(wire.Bytes(), want) {
		t.Fatalf("wire = %q, want %q", wire.Bytes(), want)
	}

	if err := ReadInstallResult(&wire); err == nil || err.Error() != "bad layer" {
		t.Fatalf("guest error = %v", err)
	}
}

func TestInstallFailureMessageBound(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer
	if err := WriteInstallResult(&wire, errors.New(strings.Repeat("€", 2000))); err != nil {
		t.Fatal(err)
	}

	data := wire.Bytes()
	if len(data) < 12 || len(data) > 12+4096 {
		t.Fatalf("frame length = %d", len(data))
	}

	if size := binary.BigEndian.Uint32(data[8:12]); size != 4095 {
		t.Fatalf("message size = %d, want 4095", size)
	}

	if !utf8.Valid(data[12:]) {
		t.Fatal("message truncated inside UTF-8 rune")
	}
}

func TestInstallResultRejectsMalformedFailure(t *testing.T) {
	t.Parallel()

	for _, wire := range []string{
		"SBXR-ER\n\x00\x00\x10\x01", // Larger than 4 KiB, without allocating or reading that payload.
		"SBXR-ER\n\x00\x00", "SBXR-ER\n\x00\x00\x00\x03ab",
		"SBXR-ER\n\x00\x00\x00\x01\xff",
	} {
		if err := ReadInstallResult(strings.NewReader(wire)); err == nil {
			t.Fatalf("malformed frame accepted: %q", wire)
		}
	}
}
