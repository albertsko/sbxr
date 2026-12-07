package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestReportInitError(t *testing.T) {
	t.Parallel()

	for _, fail := range []bool{false, true} {
		name := "stderr"
		if fail {
			name = "kmsg"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "kmsg")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}

			var (
				stderr bytes.Buffer
				writer io.Writer = &stderr
			)
			if fail {
				writer = failingWriter{}
			}

			reportInitError(writer, path, errors.New("boot failed"))

			kmsg, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			want := "sbxr-guest: boot failed\n"
			if fail {
				if string(kmsg) != want {
					t.Fatalf("kmsg = %q, want %q", kmsg, want)
				}
			} else if stderr.String() != want || len(kmsg) != 0 {
				t.Fatalf("stderr = %q, kmsg = %q", stderr.String(), kmsg)
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}
