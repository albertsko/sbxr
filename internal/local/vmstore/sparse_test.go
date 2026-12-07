package vmstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSparseLogicalBytes(t *testing.T) {
	const partial = "partial"

	t.Parallel()

	for _, kind := range []string{"zeros", "runs", partial, "short zeros", "partial data"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			data := make([]byte, (3<<20)+19)
			if kind == "runs" {
				copy(data[(1<<20)-2:], []byte("boundary"))
				copy(data[(2<<20)+4095:], []byte("blocks"))
			}

			if kind == partial {
				data = []byte{0, 0, 'x', 0, 0}
			}

			if kind == "short zeros" {
				data = make([]byte, 19)
			}

			if kind == "partial data" {
				data[len(data)-1] = 'x'
			}

			file, err := os.Create(filepath.Join(t.TempDir(), "disk"))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()

			digest, err := copySparse(t.Context(), file, bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatal(err)
			}

			if want := fmt.Sprintf("sha256:%x", sha256.Sum256(data)); digest != want {
				t.Fatalf("digest = %s, want %s", digest, want)
			}

			got, err := os.ReadFile(file.Name())
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("logical bytes differ: %v", err)
			}

			info, err := file.Stat()
			if err != nil {
				t.Fatal(err)
			}

			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				t.Fatal("missing file allocation")
			}

			if len(data) > 1<<20 && stat.Blocks*512 >= int64(len(data))/8 {
				t.Fatalf("allocated %d of %d", stat.Blocks*512, len(data))
			}
		})
	}
}

func TestSparseErrors(t *testing.T) {
	t.Parallel()

	file, err := os.Create(filepath.Join(t.TempDir(), "disk"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	if _, err := copySparse(t.Context(), file, bytes.NewReader([]byte{1}), 2); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short input: %v", err)
	}

	for _, length := range []int{0, 1 << 20} {
		src := bytes.NewReader(make([]byte, length))

		_, err := copySparse(t.Context(), file, src, int64(length)+1)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("short input after %d bytes: %v", length, err)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := copySparse(ctx, file, bytes.NewReader([]byte{1}), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}

	file.Close()

	if _, err := copySparse(t.Context(), file, bytes.NewReader([]byte{1}), 1); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("write error: %v", err)
	}
}
