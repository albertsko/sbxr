// Package dockerstream preserves input half-close across transports that reset both directions.
package dockerstream

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"syscall"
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

type streamSocket interface {
	net.Conn
	syscall.Conn
	CloseWrite() error
}

// Listener accepts framed or plain HTTP connections.
type Listener struct{ net.Listener }

// Accept wraps a connection with the input decoder.
func (l Listener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, fmt.Errorf("accept Docker stream: %w", err)
	}

	socket, ok := conn.(streamSocket)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("accepted Docker vsock lacks socket controls")
	}

	return &Input{
		streamSocket: socket, reader: bufio.NewReader(conn), remaining: 0,
		plain: false, framed: false, inputEOF: false, hijacked: false,
	}, nil
}

// Input decodes framed input selected by a leading NUL. Direct HTTP clients remain unframed.
type Input struct {
	streamSocket
	reader    *bufio.Reader
	remaining int
	plain     bool
	framed    bool
	inputEOF  bool
	hijacked  bool
}

// Read returns decoded input, preserving HTTP disconnect semantics until Hijack.
func (s *Input) Read(p []byte) (int, error) {
	if !s.plain && !s.framed {
		first, err := s.reader.Peek(1)
		if err != nil {
			return 0, err //nolint:wrapcheck // Preserve EOF and net.Conn timeout semantics.
		}

		s.framed = first[0] == 0
		s.plain = !s.framed
	}

	if s.plain {
		return s.reader.Read(p) //nolint:wrapcheck // Preserve net.Conn read semantics.
	}

	if !s.inputEOF && s.remaining == 0 {
		// Peek preserves partial headers across net/http's deadline interrupt before Hijack.
		header, err := s.reader.Peek(3)
		if err != nil {
			return 0, err //nolint:wrapcheck // Preserve net.Conn read semantics.
		}

		if header[0] != 0 {
			return 0, errors.New("invalid Docker input frame")
		}

		s.remaining = int(binary.BigEndian.Uint16(header[1:]))

		_, _ = s.reader.Discard(3) // Peek already buffered the entire header.
		if s.remaining == 0 {
			s.inputEOF = true
		}
	}

	if s.inputEOF {
		if s.hijacked {
			return 0, io.EOF
		}

		// Ordinary HTTP sees only physical disconnect. A logical EOF must not cancel a pull.
		// Hijack interrupts this read with a deadline before switching to tunnel mode.
		if _, err := s.reader.Peek(1); err != nil {
			return 0, err //nolint:wrapcheck // Preserve net.Conn read semantics.
		}

		return 0, errors.New("unexpected Docker bytes after end of input")
	}

	n, err := s.reader.Read(p[:min(len(p), s.remaining)])
	s.remaining -= n

	return n, err //nolint:wrapcheck // Preserve net.Conn read semantics.
}

// Hijack enables logical EOF after net/http has released the connection.
func (s *Input) Hijack() { s.hijacked = true }

// InputEOF reports whether the host has sent the end-of-input frame.
func (s *Input) InputEOF() bool { return s.inputEOF }

// WaitDisconnect waits for physical disconnect after logical input EOF.
func (s *Input) WaitDisconnect() { _, _ = s.reader.ReadByte() }

// RelayGuest decodes input and relays the backend response without framing.
func RelayGuest(ctx context.Context, frontend, backend net.Conn) error {
	socket, ok := frontend.(streamSocket)
	if !ok {
		return errors.New("transport lacks Docker socket controls")
	}

	input := &Input{
		streamSocket: socket, reader: bufio.NewReader(frontend), hijacked: true,
		remaining: 0, plain: false, framed: true, inputEOF: false,
	}

	return Relay(ctx, input, backend)
}

// Relay preserves input half-close and closes both directions after response completion or cancellation.
func Relay(ctx context.Context, frontend, backend net.Conn) error {
	closeBoth := func() { _ = frontend.Close(); _ = backend.Close() }
	defer closeBoth()

	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()

	writer, ok := backend.(interface{ CloseWrite() error })
	if !ok {
		return errors.New("backend lacks Docker half-close")
	}

	inputDone := make(chan error, 1)

	go func() {
		_, err := io.Copy(backend, frontend)
		if err == nil {
			err = writer.CloseWrite()
		}

		if err != nil {
			closeBoth()
		}

		if input, ok := frontend.(*Input); ok {
			if err == nil && input.InputEOF() {
				input.WaitDisconnect()
			}

			closeBoth()
		}

		inputDone <- err
	}()

	_, outputErr := io.Copy(frontend, backend)

	closeBoth()

	inputErr := <-inputDone
	if err := errors.Join(inputErr, outputErr); err != nil {
		return fmt.Errorf("relay Docker bytes: %w", err)
	}

	return nil
}
