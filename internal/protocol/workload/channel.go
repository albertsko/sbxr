// Package workload describes the private channels between a shim and its sibling VM.
package workload

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
)

// EnginePort is available only on the Docker engine VM.
const EnginePort = 2380

// The guest agent dials its control and filesystem channels and listens for stdio.
const (
	ControlPort    = 1024
	StreamPort     = 1025
	FilesystemPort = 1030
	NetworkPort    = 1031
)

// The physical host opens one multiplexed stream per guest callback.
const (
	Control        = 1
	Filesystem     = 2
	NetworkChannel = 3
)

// Relay closes both endpoints when either side disconnects.
func Relay(left, right net.Conn) {
	done := make(chan struct{})

	go func() {
		_, _ = io.Copy(left, right)
		_ = left.Close()
		_ = right.Close()

		close(done)
	}()

	_, _ = io.Copy(right, left)
	_ = left.Close()
	_ = right.Close()

	<-done
}

// WriteKind labels a new callback before either endpoint sends protocol data.
func WriteKind(w io.Writer, kind byte) error {
	if _, err := w.Write([]byte{kind}); err != nil {
		return fmt.Errorf("write workload channel: %w", err)
	}

	return nil
}

// WriteString sends a bounded length-prefixed string without reading past the next protocol.
func WriteString(w io.Writer, value string) error {
	if len(value) > 4096 {
		return fmt.Errorf("workload field exceeds 4096 bytes")
	}

	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(value))) //nolint:gosec // Length is bounded above.

	if _, err := w.Write(header[:]); err != nil {
		return fmt.Errorf("write workload field length: %w", err)
	}

	if _, err := io.WriteString(w, value); err != nil {
		return fmt.Errorf("write workload field: %w", err)
	}

	return nil
}

// ReadString receives a field without buffering subsequent filesystem or stream bytes.
func ReadString(r io.Reader) (string, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return "", fmt.Errorf("read workload field length: %w", err)
	}

	n := binary.BigEndian.Uint32(header[:])
	if n > 4096 {
		return "", fmt.Errorf("workload field exceeds 4096 bytes")
	}

	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", fmt.Errorf("read workload field: %w", err)
	}

	return string(buf), nil
}

// WriteResources requests VM resources. Zero selects the named host's default.
func WriteResources(w io.Writer, cpus uint8, memory uint32) error {
	header := [9]byte{'s', 'b', 'x', 1, cpus}
	binary.BigEndian.PutUint32(header[5:], memory)

	if _, err := w.Write(header[:]); err != nil {
		return fmt.Errorf("request workload VM: %w", err)
	}

	return nil
}

// ReadResources validates the launch protocol before the daemon allocates a VM.
func ReadResources(r io.Reader) (uint8, uint32, error) {
	var header [9]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, 0, fmt.Errorf("read workload request: %w", err)
	}

	if string(header[:4]) != "sbx\x01" {
		return 0, 0, fmt.Errorf("unknown workload launch protocol")
	}

	return header[4], binary.BigEndian.Uint32(header[5:]), nil
}

// ProjectMount selects a subdirectory of one share approved by the physical host.
type ProjectMount struct {
	Index    int
	Relative string
	Tag      string
	ReadOnly bool
}
