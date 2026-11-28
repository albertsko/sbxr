package guestapi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"testing/iotest"
)

func TestFrameRoundTrip(t *testing.T) {
	t.Parallel()

	want := Hello{
		Version: ProtocolVersion,
		Stream:  StreamShell,
		Shell: &ShellSetup{
			SessionID: "0123456789abcdef0123456789abcdef",
			Rows:      24,
			Columns:   80,
		},
	}

	var framed bytes.Buffer
	if err := WriteFrame(&framed, want); err != nil {
		t.Fatal(err)
	}

	var got Hello
	if err := ReadFrame(iotest.OneByteReader(&framed), &got); err != nil {
		t.Fatal(err)
	}

	if got.Version != want.Version || got.Stream != want.Stream || got.Shell == nil || *got.Shell != *want.Shell {
		t.Errorf("round trip = %#v, want %#v", got, want)
	}
}

func TestReadFrameRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		frame []byte
		is    error
	}{
		{
			name:  "missing length",
			frame: []byte{0},
		},
		{
			name:  "missing payload",
			frame: frameBytes(5, []byte("{}")),
		},
		{
			name:  "oversized",
			frame: frameBytes(MaxFrameSize+1, nil),
			is:    ErrFrameTooLarge,
		},
		{
			name:  "invalid JSON",
			frame: framedPayload([]byte("{")),
		},
		{
			name:  "unknown member",
			frame: framedPayload([]byte(`{"unknown":1}`)),
		},
		{
			name:  "duplicate member",
			frame: framedPayload([]byte(`{"version":1,"version":1}`)),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var got Hello

			err := ReadFrame(bytes.NewReader(tt.frame), &got)
			if err == nil {
				t.Fatal("ReadFrame succeeded")
			}

			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("ReadFrame error = %v, want errors.Is(_, %v)", err, tt.is)
			}
		})
	}
}

func TestWriteFrameRejectsOversizedValue(t *testing.T) {
	t.Parallel()

	value := struct {
		Value string `json:"value"`
	}{
		Value: strings.Repeat("x", MaxFrameSize),
	}

	err := WriteFrame(&bytes.Buffer{}, value)
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Errorf("WriteFrame error = %v, want errors.Is(_, ErrFrameTooLarge)", err)
	}
}

func frameBytes(size int, payload []byte) []byte {
	frame := make([]byte, 4, 4+len(payload))
	binary.BigEndian.PutUint32(frame, uint32(size))

	return append(frame, payload...)
}

func framedPayload(payload []byte) []byte {
	return frameBytes(len(payload), payload)
}
