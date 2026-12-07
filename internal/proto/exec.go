package proto

import (
	"encoding/binary"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// ExecFrame carries one bounded exec stream message.
type ExecFrame struct {
	Type byte
	Data []byte
}

// ReadExecFrame reads one exec stream message.
func ReadExecFrame(reader io.Reader) (ExecFrame, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return ExecFrame{}, fmt.Errorf("read exec header: %w", err)
	}

	if err := validateExecFrame(header[0], binary.BigEndian.Uint32(header[1:])); err != nil {
		return ExecFrame{}, err
	}

	frame := ExecFrame{Type: header[0], Data: make([]byte, binary.BigEndian.Uint32(header[1:]))}
	if _, err := io.ReadFull(reader, frame.Data); err != nil {
		return ExecFrame{}, fmt.Errorf("read exec payload: %w", err)
	}

	if frame.Type == 7 && !utf8.Valid(frame.Data) {
		return ExecFrame{}, fmt.Errorf("invalid UTF-8 diagnostic")
	}

	return frame, nil
}

func validateExecFrame(kind byte, length uint32) error {
	if length > 64<<10 || kind < 1 || kind > 7 || (kind == 2 && length != 0) ||
		((kind == 5 || kind == 6) && length != 4) {
		return fmt.Errorf("invalid exec frame type %d or length %d", kind, length)
	}

	return nil
}

// WriteExecFrame writes a complete exec message, including on short writers.
func WriteExecFrame(writer io.Writer, frame ExecFrame) error {
	if frame.Type == 7 && !utf8.Valid(frame.Data) {
		return fmt.Errorf("invalid UTF-8 diagnostic")
	}

	if len(frame.Data) > 64<<10 {
		return fmt.Errorf("invalid exec frame length %d", len(frame.Data))
	}

	length := uint32(len(frame.Data)) // #nosec G115 -- The payload is bounded to 64 KiB above.

	if err := validateExecFrame(frame.Type, length); err != nil {
		return err
	}

	var header [5]byte

	header[0] = frame.Type
	binary.BigEndian.PutUint32(header[1:], length)

	for _, data := range [][]byte{header[:], frame.Data} {
		for len(data) > 0 {
			n, err := writer.Write(data)
			if err != nil {
				return fmt.Errorf("write exec frame: %w", err)
			}

			if n <= 0 || n > len(data) {
				return fmt.Errorf("write exec frame: %w", io.ErrShortWrite)
			}

			data = data[n:]
		}
	}

	return nil
}

// ExecUpgrade identifies the versioned command stream.
const ExecUpgrade = "sbxr-exec-v1"

// ExecRequest supplies an explicit command and optional terminal dimensions.
type ExecRequest struct {
	Argv  []string `json:"argv"`
	TTY   bool     `json:"tty"`
	Rows  uint16   `json:"rows"`
	Cols  uint16   `json:"cols"`
	Shell bool     `json:"shell,omitzero"`
}

// Validate checks a command request before a process is launched.
func (request ExecRequest) Validate() error {
	if request.Shell && len(request.Argv) != 0 {
		return fmt.Errorf("shell request must not contain argv")
	}

	if !request.Shell && (len(request.Argv) == 0 || request.Argv[0] == "") {
		return fmt.Errorf("exec argv must not be empty")
	}

	for _, arg := range request.Argv {
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("exec argv contains NUL")
		}
	}

	if request.TTY && (request.Rows == 0 || request.Cols == 0) {
		return fmt.Errorf("terminal dimensions must be nonzero")
	}

	if !request.TTY && (request.Rows != 0 || request.Cols != 0) {
		return fmt.Errorf("non-terminal request contains terminal dimensions")
	}

	return nil
}

// ExecSetup binds the guest data stream to an independently cancellable session.
type ExecSetup struct {
	SessionID string      `json:"session_id"`
	Request   ExecRequest `json:"request"`
}
