package backup

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// Each record is an aligned disk offset and a full block. An offset equal
// to the disk capacity ends the stream, including for a completely empty disk.
const blockSize = 64 << 10

func writeStream(ctx context.Context, w io.Writer, raw []byte, disk *os.File, size int64) error {
	if err := binary.Write(w, binary.LittleEndian, int64(len(raw))); err != nil {
		return fmt.Errorf("write header length: %w", err)
	}

	if _, err := w.Write(raw); err != nil {
		return fmt.Errorf("write header: %w", err)
	}

	block := make([]byte, blockSize)
	zero := make([]byte, blockSize)

	for offset := int64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("export disk: %w", err)
		}

		if _, err := disk.ReadAt(block, offset); err != nil {
			return fmt.Errorf("read disk at %d: %w", offset, err)
		}

		if bytes.Equal(block, zero) {
			offset = nextBlock(disk, offset+blockSize, size)
			continue
		}

		if err := binary.Write(w, binary.LittleEndian, offset); err != nil {
			return fmt.Errorf("write block offset: %w", err)
		}

		if _, err := w.Write(block); err != nil {
			return fmt.Errorf("write block: %w", err)
		}

		offset += blockSize
	}

	if err := binary.Write(w, binary.LittleEndian, size); err != nil {
		return fmt.Errorf("write end marker: %w", err)
	}

	return nil
}

func nextBlock(disk *os.File, offset, size int64) int64 {
	data, err := unix.Seek(int(disk.Fd()), offset, unix.SEEK_DATA)
	if errors.Is(err, unix.ENXIO) {
		return size
	}

	if err != nil { // Filesystems without SEEK_DATA still omit zero blocks.
		return offset
	}

	return data - data%blockSize
}

func readBlocks(ctx context.Context, r io.Reader, disk *os.File, size int64) error {
	if err := disk.Truncate(size); err != nil {
		return fmt.Errorf("set disk capacity: %w", err)
	}

	block := make([]byte, blockSize)

	var next int64

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("import disk: %w", err)
		}

		var offset int64
		if err := binary.Read(r, binary.LittleEndian, &offset); err != nil {
			return fmt.Errorf("read block offset: %w", err)
		}

		if offset == size {
			break
		}

		if offset < next || offset > size || offset%blockSize != 0 {
			return fmt.Errorf("invalid backup block offset %d", offset)
		}

		if _, err := io.ReadFull(r, block); err != nil {
			return fmt.Errorf("read block: %w", err)
		}

		if _, err := disk.WriteAt(block, offset); err != nil {
			return fmt.Errorf("write disk at %d: %w", offset, err)
		}

		next = offset + blockSize
	}

	if _, err := io.ReadFull(r, block[:1]); !errors.Is(err, io.EOF) {
		return errors.Join(errors.New("invalid backup ending"), err)
	}

	return nil
}
