// Package stream transports the Docker client's write-half close across virtio-vsock.
package stream

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const maxFrame = 32 << 10

// Send writes length-prefixed blocks and a zero length when the client closes its input.
func Send(dst io.Writer, src io.Reader) error {
	var buf [maxFrame + 4]byte
	for {
		n, err := src.Read(buf[4:])
		if n > 0 {
			binary.BigEndian.PutUint32(buf[:4], uint32(n)) //nolint:gosec // The frame buffer bounds the read.

			if _, writeErr := dst.Write(buf[:n+4]); writeErr != nil {
				return fmt.Errorf("send frame: %w", writeErr)
			}
		}

		if errors.Is(err, io.EOF) {
			clear(buf[:4])

			if _, err := dst.Write(buf[:4]); err != nil {
				return fmt.Errorf("send end of input: %w", err)
			}

			return nil
		}

		if err != nil {
			return fmt.Errorf("read client: %w", err)
		}
	}
}

// Receive copies client bytes until the client closes its input.
func Receive(dst io.Writer, src io.Reader) error {
	var header [4]byte
	for {
		if _, err := io.ReadFull(src, header[:]); err != nil {
			return fmt.Errorf("read frame: %w", err)
		}

		n := binary.BigEndian.Uint32(header[:])
		if n == 0 {
			return nil
		}

		if n > maxFrame {
			return fmt.Errorf("frame exceeds %d bytes", maxFrame)
		}

		if _, err := io.CopyN(dst, src, int64(n)); err != nil {
			return fmt.Errorf("copy frame: %w", err)
		}
	}
}
