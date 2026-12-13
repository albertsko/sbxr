// Package network provides the VM owner's private Ethernet link to libkrun.
package network

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// libkrun's virtio/net/mod.rs reserves a virtio_net_hdr_v1 in MAX_BUFFER_SIZE.
const maxFrame = 65562 - 12

// Ethernet supports one reader and one writer concurrently. It never routes
// packets to the host network. Stop using the stream after any framing error.
type Ethernet struct {
	conn net.Conn
	rx   [maxFrame]byte
}

// NewEthernet returns the owner endpoint and a blocking Unix stream for the
// VM process. Pass the file via exec.Cmd.ExtraFiles and close it after Start.
func NewEthernet() (*Ethernet, *os.File, error) {
	// Darwin lacks SOCK_CLOEXEC. Prevent concurrent exec from leaking either end.
	syscall.ForkLock.RLock()

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}

	syscall.ForkLock.RUnlock()

	if err != nil {
		return nil, nil, fmt.Errorf("create Ethernet socket pair: %w", err)
	}

	host := os.NewFile(uintptr(fds[0]), "ethernet-host")
	defer func() { _ = host.Close() }()

	vm := os.NewFile(uintptr(fds[1]), "ethernet-vm")

	conn, err := net.FileConn(host)
	if err != nil {
		_ = vm.Close()
		return nil, nil, fmt.Errorf("open Ethernet host endpoint: %w", err)
	}

	return &Ethernet{conn: conn, rx: [maxFrame]byte{}}, vm, nil
}

// ReadFrame returns an untrusted Ethernet frame valid until the next read.
func (e *Ethernet) ReadFrame() ([]byte, error) {
	// libkrun's virtio/net/unixstream.rs replaces the virtio header with
	// a big-endian byte count that excludes the count itself.
	var header [4]byte
	if _, err := io.ReadFull(e.conn, header[:]); err != nil {
		return nil, fmt.Errorf("read Ethernet length: %w", err)
	}

	size := binary.BigEndian.Uint32(header[:])
	if size < 14 || size > maxFrame {
		return nil, fmt.Errorf("invalid Ethernet frame length %d", size)
	}

	frame := e.rx[:size:size]
	if _, err := io.ReadFull(e.conn, frame); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.ErrUnexpectedEOF
		}

		return nil, fmt.Errorf("read Ethernet frame: %w", err)
	}

	return frame, nil
}

// WriteFrame sends a host-generated Ethernet frame to the VM.
func (e *Ethernet) WriteFrame(frame []byte) error {
	size := len(frame)
	if size < 14 || size > maxFrame {
		return fmt.Errorf("invalid Ethernet frame length %d", size)
	}

	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(size))

	packet := net.Buffers{header[:], frame}
	if _, err := packet.WriteTo(e.conn); err != nil {
		return fmt.Errorf("write Ethernet frame: %w", err)
	}

	return nil
}

// Discard drains guest traffic without forwarding or replying until VM exit.
func (e *Ethernet) Discard() error {
	if _, err := io.Copy(io.Discard, e.conn); err != nil {
		return fmt.Errorf("discard Ethernet traffic: %w", err)
	}

	return nil
}

// Close interrupts pending reads and writes.
func (e *Ethernet) Close() error {
	if err := e.conn.Close(); err != nil {
		return fmt.Errorf("close Ethernet endpoint: %w", err)
	}

	return nil
}
