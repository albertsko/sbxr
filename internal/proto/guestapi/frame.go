package guestapi

import (
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
)

var ErrFrameTooLarge = errors.New("guestapi frame is too large")

// WriteFrame writes one bounded, length-prefixed JSON value.
func WriteFrame(w io.Writer, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("marshal guestapi frame: %w", err)
	}

	if len(payload) > MaxFrameSize {
		return fmt.Errorf("%w: %d bytes exceeds %d", ErrFrameTooLarge, len(payload), MaxFrameSize)
	}

	var header [4]byte
	// MaxFrameSize is smaller than uint32, so the checked length always fits.
	binary.BigEndian.PutUint32(header[:], uint32(len(payload))) // #nosec G115

	if err := writeAll(w, header[:]); err != nil {
		return fmt.Errorf("write guestapi frame length: %w", err)
	}

	if err := writeAll(w, payload); err != nil {
		return fmt.Errorf("write guestapi frame payload: %w", err)
	}

	return nil
}

// ReadFrame reads one bounded, length-prefixed JSON value.
func ReadFrame(r io.Reader, value any) error {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return fmt.Errorf("read guestapi frame length: %w", err)
	}

	size := binary.BigEndian.Uint32(header[:])
	if size > MaxFrameSize {
		return fmt.Errorf("%w: %d bytes exceeds %d", ErrFrameTooLarge, size, MaxFrameSize)
	}

	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return fmt.Errorf("read guestapi frame payload: %w", err)
	}

	if err := json.Unmarshal(payload, value, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("unmarshal guestapi frame: %w", err)
	}

	return nil
}

func writeAll(w io.Writer, payload []byte) error {
	for len(payload) > 0 {
		n, err := w.Write(payload)
		if err != nil {
			return fmt.Errorf("write bytes: %w", err)
		}

		if n == 0 {
			return io.ErrShortWrite
		}

		payload = payload[n:]
	}

	return nil
}
