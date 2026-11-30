package dockerproxy

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
)

type streamSocket interface {
	net.Conn
	syscall.Conn
	CloseWrite() error
}

type guestListener struct{ net.Listener }

func (l guestListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, fmt.Errorf("accept Docker stream: %w", err)
	}

	socket, ok := conn.(streamSocket)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("accepted Docker vsock lacks socket controls")
	}

	return &guestInput{
		streamSocket: socket, reader: bufio.NewReader(conn), remaining: 0,
		plain: false, framed: false, inputEOF: false, hijacked: false,
	}, nil
}

// A leading NUL selects the host endpoint's framed input. Direct HTTP clients remain unframed.
type guestInput struct {
	streamSocket
	reader    *bufio.Reader
	remaining int
	plain     bool
	framed    bool
	inputEOF  bool
	hijacked  bool
}

func (s *guestInput) Read(p []byte) (int, error) {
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
