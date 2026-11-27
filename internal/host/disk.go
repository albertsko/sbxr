package host

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
)

// expandDisk preserves zero-filled ranges as holes in the private raw disk.
func expandDisk(source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open guest image: %w", err)
	}
	defer func() { _ = in.Close() }()

	z, err := gzip.NewReader(in)
	if err != nil {
		return fmt.Errorf("open compressed disk: %w", err)
	}
	defer func() { _ = z.Close() }()

	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create disk: %w", err)
	}
	defer func() { _ = out.Close() }()

	buf := make([]byte, 64<<10)
	zeros := make([]byte, len(buf))

	var size int64

	for {
		n, readErr := io.ReadFull(z, buf)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return fmt.Errorf("read disk: %w", readErr)
		}

		if bytes.Equal(buf[:n], zeros[:n]) {
			_, err = out.Seek(int64(n), io.SeekCurrent)
		} else {
			_, err = out.Write(buf[:n])
		}

		if err != nil {
			return fmt.Errorf("expand disk: %w", err)
		}

		size += int64(n)

		if readErr != nil {
			break
		}
	}

	if err := out.Truncate(size); err != nil {
		return fmt.Errorf("set disk size: %w", err)
	}

	if err := out.Sync(); err != nil {
		return fmt.Errorf("sync disk: %w", err)
	}

	return nil
}
