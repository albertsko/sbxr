package vmstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
)

func copySparse(ctx context.Context, dst *os.File, src io.Reader, size int64) (string, error) {
	hash := sha256.New()
	buffer := make([]byte, 1<<20)

	for remaining := size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("copy sparse disk: %w", err)
		}

		chunk := buffer[:min(int64(len(buffer)), remaining)]
		if _, err := io.ReadFull(src, chunk); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}

			return "", fmt.Errorf("read sparse disk: %w", err)
		}

		_, _ = hash.Write(chunk)

		if err := writeSparseChunk(dst, chunk); err != nil {
			return "", &sparseDestinationError{cause: err}
		}

		remaining -= int64(len(chunk))
	}

	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("finish sparse disk: %w", err)
	}

	if err := dst.Truncate(size); err != nil {
		return "", &sparseDestinationError{cause: fmt.Errorf("truncate sparse disk: %w", err)}
	}

	return fmt.Sprintf("sha256:%x", hash.Sum(nil)), nil
}

func writeSparseChunk(dst *os.File, chunk []byte) error {
	var zero [4096]byte
	for start := 0; start < len(chunk); {
		end := min(start+len(zero), len(chunk))

		hole := bytes.Equal(chunk[start:end], zero[:end-start])
		for end < len(chunk) {
			next := min(end+len(zero), len(chunk))
			if bytes.Equal(chunk[end:next], zero[:next-end]) != hole {
				break
			}

			end = next
		}

		if hole {
			if _, err := dst.Seek(int64(end-start), io.SeekCurrent); err != nil {
				return fmt.Errorf("seek sparse disk: %w", err)
			}
		} else {
			written, err := dst.Write(chunk[start:end])
			if err != nil {
				return fmt.Errorf("write sparse disk: %w", err)
			}

			if written != end-start {
				return fmt.Errorf("write sparse disk: %w", io.ErrShortWrite)
			}
		}

		start = end
	}

	return nil
}

// sparseDestinationError distinguishes local disk I/O from archive input failures.
type sparseDestinationError struct {
	cause error
}

func (e *sparseDestinationError) Error() string { return e.cause.Error() }
func (e *sparseDestinationError) Unwrap() error { return e.cause }
