package install

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestReceiveCountedLayers(t *testing.T) {
	t.Parallel()

	for _, truncated := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "interrupted"}[truncated], func(t *testing.T) {
			t.Parallel()

			var stream bytes.Buffer
			if err := guestapi.WriteFrame(&stream, 2); err != nil {
				t.Fatal(err)
			}

			for _, data := range []string{"first", "last"} {
				layer, blob := layerFixture(
					t,
					"plain",
					[]*tar.Header{{Name: "result", Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(data))}},
					data,
				)
				if err := guestapi.WriteFrame(&stream, layer); err != nil {
					t.Fatal(err)
				}

				stream.Write(blob)
			}

			data := stream.Bytes()
			if truncated {
				data = data[:len(data)-1]
			}

			root := t.TempDir()

			err := receiveLayers(root, bytes.NewReader(data))
			if truncated {
				if err == nil {
					t.Fatal("interrupted layer accepted")
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			got, err := os.ReadFile(filepath.Join(root, "result"))
			if err != nil || string(got) != "last" {
				t.Fatalf("result = %q, %v", got, err)
			}
		})
	}
}
