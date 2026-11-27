// Command buildkernel extracts a bootable kernel from an Ubuntu vmlinuz file.
package main

import (
	"bytes"
	"context"
	"debug/pe"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: buildkernel vmlinuz > kernel")
		os.Exit(2)
	}

	if err := extract(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func extract(path string) error {
	data, err := os.ReadFile(path) //nolint:gosec // Build input selected by the caller.
	if err != nil {
		return fmt.Errorf("read Ubuntu kernel: %w", err)
	}

	data, err = payload(data)
	if err != nil {
		return err
	}

	cmd := exec.CommandContext(context.Background(), "zstd", "-dc")
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("decompress Ubuntu kernel: %w", err)
	}

	return nil
}

func payload(data []byte) ([]byte, error) {
	if len(data) < 600 || string(data[514:518]) != "HdrS" {
		image, err := pe.NewFile(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("open Ubuntu EFI kernel: %w", err)
		}

		if section := image.Section(".linux"); section != nil {
			data, err = section.Data()
			if err != nil {
				return nil, fmt.Errorf("read EFI kernel section: %w", err)
			}
		}

		if len(data) < 32 || string(data[4:8]) != "zimg" || string(data[24:28]) != "zstd" {
			return nil, errors.New("expected arm64 EFI zboot kernel with zstd payload")
		}

		return region(data, 0, 8, 12, 0)
	}

	// The x86 boot payload includes a four-byte uncompressed size after the frame.
	sectors := uint64(data[497])
	if sectors == 0 {
		sectors = 4
	}

	setup := (sectors + 1) * 512

	return region(data, setup, 584, 588, 4)
}

func region(data []byte, base uint64, offsetField, sizeField int, trailer uint64) ([]byte, error) {
	start := base + uint64(binary.LittleEndian.Uint32(data[offsetField:]))
	size := uint64(binary.LittleEndian.Uint32(data[sizeField:]))

	end := start + size
	if end > uint64(len(data)) || size <= trailer {
		return nil, errors.New("compressed kernel extends outside boot image")
	}

	return data[start : end-trailer], nil
}
