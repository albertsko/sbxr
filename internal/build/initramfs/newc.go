// Package initramfs writes reproducible boot archives.
package initramfs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
)

// Write builds an uncompressed newc archive containing only the static init executable.
func Write(w io.Writer, init string) error {
	data, err := os.ReadFile(init)
	if err != nil {
		return fmt.Errorf("read init: %w", err)
	}

	if !staticELF(data) {
		return fmt.Errorf("%s is not a static 64-bit ELF", init)
	}

	var buffer bytes.Buffer
	record(&buffer, 1, "init", 0o100755, data)
	record(&buffer, 0, "TRAILER!!!", 0, nil)

	if _, err := w.Write(buffer.Bytes()); err != nil {
		return fmt.Errorf("write archive: %w", err)
	}

	return nil
}

func staticELF(data []byte) bool {
	if len(data) < 64 || string(data[:5]) != "\x7fELF\x02" {
		return false
	}

	offset := binary.LittleEndian.Uint64(data[32:40])
	size := uint64(binary.LittleEndian.Uint16(data[54:56]))

	count := uint64(binary.LittleEndian.Uint16(data[56:58]))
	for range count {
		if offset > uint64(len(data))-4 || binary.LittleEndian.Uint32(data[offset:offset+4]) == 3 {
			return false
		}

		offset += size
	}

	return true
}

func record(buffer *bytes.Buffer, inode int, name string, mode int, data []byte) {
	buffer.WriteString("070701")

	for _, field := range []int64{
		int64(inode), int64(mode), 0, 0, 1, 0, int64(len(data)),
		0, 0, 0, 0, int64(len(name) + 1), 0,
	} {
		fmt.Fprintf(buffer, "%08x", field)
	}

	buffer.WriteString(name)
	buffer.WriteByte(0)

	for buffer.Len()%4 != 0 {
		buffer.WriteByte(0)
	}

	buffer.Write(data)

	for buffer.Len()%4 != 0 {
		buffer.WriteByte(0)
	}
}
