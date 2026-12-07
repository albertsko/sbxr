package boot

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var errDisksMissing = errors.New("guest disks not yet present")

func findDisks(sysBlock string, rootSerial, dataSerial string) (root, data string, err error) {
	if rootSerial == "" || dataSerial == "" || rootSerial == dataSerial {
		return "", "", errors.New("root and data serials must be nonempty and distinct")
	}

	entries, err := os.ReadDir(sysBlock)
	if err != nil {
		return "", "", fmt.Errorf("scan block devices: %w", err)
	}

	for _, entry := range entries {
		serial, err := os.ReadFile(filepath.Join(sysBlock, entry.Name(), "serial"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			return "", "", fmt.Errorf("read %s serial: %w", entry.Name(), err)
		}

		switch strings.TrimRight(string(serial), "\n") {
		case rootSerial:
			if root != "" {
				return "", "", fmt.Errorf("duplicate root serial %q", rootSerial)
			}

			root = entry.Name()
		case dataSerial:
			if data != "" {
				return "", "", fmt.Errorf("duplicate data serial %q", dataSerial)
			}

			data = entry.Name()
		}
	}

	if root == "" || data == "" {
		return "", "", errDisksMissing
	}

	return root, data, nil
}

func sectorsToBytes(text string) (int64, error) {
	sectors, err := strconv.ParseUint(strings.TrimSpace(text), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse disk sectors: %w", err)
	}

	if sectors == 0 || sectors > math.MaxInt64/512 {
		return 0, fmt.Errorf("invalid disk sector count: %d", sectors)
	}

	return int64(sectors) * 512, nil
}

func dataAction(r io.ReaderAt, size int64, mayFormat bool) (string, error) {
	var magic [2]byte
	if err := readDiskAt(r, magic[:], 1080); err != nil {
		return "", err
	}

	if magic == [2]byte{0x53, 0xef} {
		return "check", nil
	}

	if !mayFormat {
		return "", errors.New("data disk formatting is not permitted")
	}

	const mib = 1 << 20
	if size < 2*mib {
		return "", errors.New("data disk is smaller than 2 MiB")
	}

	window := make([]byte, mib)
	for _, offset := range []int64{0, size - mib} {
		if err := readDiskAt(r, window, offset); err != nil {
			return "", err
		}

		if bytes.Count(window, []byte{0}) != len(window) {
			return "", fmt.Errorf("data disk is not blank at window offset %d", offset)
		}
	}

	return "format", nil
}

func readDiskAt(r io.ReaderAt, buf []byte, offset int64) error {
	n, err := r.ReadAt(buf, offset)
	if err != nil {
		return fmt.Errorf("read data disk at %d: %w", offset, err)
	}

	if n != len(buf) {
		return fmt.Errorf("read data disk at %d: %w", offset, io.ErrUnexpectedEOF)
	}

	return nil
}

func checkStatus(code int) error {
	if code < 0 || code > 3 {
		return fmt.Errorf("data filesystem check failed with status %d", code)
	}

	return nil
}

func bootMode(line string) (string, error) {
	mode := "normal"
	seen := false

	for field := range strings.FieldsSeq(line) {
		key, value, _ := strings.Cut(field, "=")
		if key != "sbxr.mode" {
			continue
		}

		if seen || (value != "install" && value != "normal") {
			return "", errors.New("unknown or duplicate sbxr.mode")
		}

		seen, mode = true, value
	}

	return mode, nil
}
