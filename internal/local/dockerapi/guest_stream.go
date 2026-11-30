package dockerapi

import (
	"encoding/binary"
	"fmt"
	"math"
	"net"
)

// GuestStream encodes the client direction across libkrun, whose native EOF resets both directions.
// Each frame has a NUL byte (not an HTTP method byte), a big-endian uint16 length, and its payload.
// An empty frame means end of input. The response direction remains a raw byte stream.
func GuestStream(conn net.Conn) net.Conn {
	return &guestStream{Conn: conn}
}

type guestStream struct{ net.Conn }

func (s *guestStream) Write(p []byte) (int, error) {
	var written int

	for len(p) > 0 {
		size := min(len(p), math.MaxUint16)
		if err := s.frame(p[:size]); err != nil {
			return written, err
		}

		written += size
		p = p[size:]
	}

	return written, nil
}

func (s *guestStream) CloseWrite() error {
	return s.frame(nil)
}

func (s *guestStream) frame(p []byte) error {
	var header [3]byte
	binary.BigEndian.PutUint16(header[1:], uint16(len(p))) // #nosec G115 -- Write bounds each frame.

	buffers := net.Buffers{header[:], p}
	if _, err := buffers.WriteTo(s.Conn); err != nil {
		return fmt.Errorf("write Docker input frame: %w", err)
	}

	return nil
}
