package stream

import (
	"encoding/binary"
	"fmt"
	"io"
)

// WriteDatagram prefixes a UDP payload with its wire length.
func WriteDatagram(w io.Writer, payload []byte) error {
	if len(payload) > 65535 {
		return fmt.Errorf("UDP payload exceeds 65535 bytes")
	}

	var size [2]byte
	binary.BigEndian.PutUint16(size[:], uint16(len(payload))) //nolint:gosec // Size was checked above.

	if _, err := w.Write(size[:]); err != nil {
		return fmt.Errorf("write datagram size: %w", err)
	}

	if _, err := w.Write(payload); err != nil {
		return fmt.Errorf("write datagram: %w", err)
	}

	return nil
}

// ReadDatagram reads one complete UDP payload into buf.
func ReadDatagram(r io.Reader, buf []byte) ([]byte, error) {
	var size [2]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, fmt.Errorf("read datagram size: %w", err)
	}

	n := int(binary.BigEndian.Uint16(size[:]))
	if n > len(buf) {
		return nil, fmt.Errorf("datagram exceeds receive buffer")
	}

	if _, err := io.ReadFull(r, buf[:n]); err != nil {
		return nil, fmt.Errorf("read datagram: %w", err)
	}

	return buf[:n], nil
}
