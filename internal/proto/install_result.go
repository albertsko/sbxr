package proto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const maxInstallMessage = 4096

// WriteInstallResult writes success or a failure message capped at 4 KiB of UTF-8.
func WriteInstallResult(w io.Writer, result error) error {
	if result == nil {
		if _, err := io.WriteString(w, "SBXR-OK\n"); err != nil {
			return fmt.Errorf("write install success: %w", err)
		}

		return nil
	}

	message := []byte(strings.ToValidUTF8(result.Error(), "\uFFFD"))
	if len(message) > maxInstallMessage {
		message = message[:maxInstallMessage]
		for !utf8.Valid(message) {
			message = message[:len(message)-1]
		}
	}

	frame := make([]byte, 12+len(message))
	copy(frame, "SBXR-ER\n")
	binary.BigEndian.PutUint32(frame[8:12], uint32(len(message))) // #nosec G115 -- Message is bounded to 4 KiB.
	copy(frame[12:], message)

	if _, err := io.Copy(w, bytes.NewReader(frame)); err != nil {
		return fmt.Errorf("write install failure: %w", err)
	}

	return nil
}

// ReadInstallResult reads a bounded completion record and returns the guest's failure message.
func ReadInstallResult(r io.Reader) error {
	var tag [8]byte
	if _, err := io.ReadFull(r, tag[:]); err != nil {
		return fmt.Errorf("read install acknowledgement: %w", err)
	}

	switch string(tag[:]) {
	case "SBXR-OK\n":
		return nil
	case "SBXR-ER\n":
		var length [4]byte
		if _, err := io.ReadFull(r, length[:]); err != nil {
			return fmt.Errorf("read install failure length: %w", err)
		}

		size := binary.BigEndian.Uint32(length[:])
		if size > maxInstallMessage {
			return errors.New("install failure message exceeds 4 KiB")
		}

		message := make([]byte, size)
		if _, err := io.ReadFull(r, message); err != nil {
			return fmt.Errorf("read install failure message: %w", err)
		}

		if !utf8.Valid(message) {
			return errors.New("install failure message is not UTF-8")
		}

		return errors.New(string(message))
	default:
		return errors.New("invalid install acknowledgement")
	}
}
