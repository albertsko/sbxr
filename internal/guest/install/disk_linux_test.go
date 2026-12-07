package install

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestLayerFailureAcknowledgedBeforeClose(t *testing.T) {
	t.Parallel()
	layer, blob := layerFixture(
		t,
		"plain",
		[]*tar.Header{{Name: "../escape", Mode: 0o644, Typeflag: tar.TypeReg, Size: 3}},
		"bad",
	)

	guest, host := net.Pipe()
	defer host.Close()

	if err := host.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()

	done := make(chan error, 1)
	go func() { done <- finishInstall(guest, receiveLayers(root, guest)) }()

	if err := guestapi.WriteFrame(host, 1); err != nil {
		t.Fatal(err)
	}

	if err := guestapi.WriteFrame(host, layer); err != nil {
		t.Fatal(err)
	}

	if _, err := host.Write(blob); err != nil {
		t.Fatal(err)
	}

	wire, err := io.ReadAll(host)
	if err != nil {
		t.Fatal(err)
	}

	if len(wire) < 12 || string(wire[:8]) != "SBXR-ER\n" {
		t.Fatalf("socket closed without failure frame: %q", wire)
	}

	if size := binary.BigEndian.Uint32(wire[8:12]); int(size) != len(wire)-12 || size > 4096 {
		t.Fatalf("bad failure size %d", size)
	}

	if !strings.Contains(string(wire[12:]), "escaping layer name") {
		t.Fatalf("lost layer diagnostic: %q", wire)
	}

	if err := <-done; err == nil || !strings.Contains(err.Error(), "escaping layer name") {
		t.Fatalf("installer error = %v", err)
	}
}
