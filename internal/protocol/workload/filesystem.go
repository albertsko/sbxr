package workload

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
)

// FuseMaxWrite leaves room for the FUSE request header in a local packet.
const FuseMaxWrite = 64 << 10

// RelayFilesystem preserves the FUSE device's one-message-per-syscall contract.
func RelayFilesystem(stream net.Conn, device *os.File) error {
	fd := int(device.Fd())
	if err := syscall.SetNonblock(fd, false); err != nil {
		return fmt.Errorf("configure filesystem device: %w", err)
	}

	result := make(chan error, 1)
	go func() {
		result <- writeFusePackets(stream, fd)

		_ = stream.Close()
	}()

	var header [4]byte

	buf := make([]byte, FuseMaxWrite+4096)

	for {
		if _, err := io.ReadFull(stream, header[:]); err != nil {
			select {
			case deviceErr := <-result:
				return deviceErr
			default:
				return fmt.Errorf("read filesystem packet length: %w", err)
			}
		}

		size := binary.BigEndian.Uint32(header[:])
		if size < 16 || uint64(size) > uint64(len(buf)) {
			return fmt.Errorf("invalid FUSE packet size %d", size)
		}

		if _, err := io.ReadFull(stream, buf[:size]); err != nil {
			return fmt.Errorf("read filesystem packet: %w", err)
		}

		// A request can be interrupted before its response reaches /dev/fuse.
		if n, err := syscall.Write(fd, buf[:size]); errors.Is(err, syscall.ENOENT) {
			continue
		} else if err != nil {
			return fmt.Errorf("write filesystem device: %w", err)
		} else if n != int(size) {
			return io.ErrShortWrite
		}
	}
}

func writeFusePackets(stream net.Conn, fd int) error {
	buf := make([]byte, FuseMaxWrite+4096+4)
	for {
		n, err := syscall.Read(fd, buf[4:])
		if errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.ENOENT) {
			continue
		}

		if err == nil && n == 0 {
			return io.EOF
		}

		if err != nil {
			return fmt.Errorf("read filesystem device: %w", err)
		}

		binary.BigEndian.PutUint32(buf[:4], uint32(n)) //nolint:gosec // n fits in the packet buffer.

		if _, err := stream.Write(buf[:4+n]); err != nil {
			return fmt.Errorf("send filesystem packet: %w", err)
		}
	}
}
