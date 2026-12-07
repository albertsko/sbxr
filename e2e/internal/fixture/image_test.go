package fixture

import (
	"archive/tar"
	"io"
	"runtime"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

func TestImagePreservesLayerAndProcessMetadata(t *testing.T) {
	t.Parallel()

	files := []imageFile{{"installed", 0o644, []byte("first")}, {"../escape", 0o755, []byte("last")}}
	image := buildImage(t, files, v1.Config{Entrypoint: []string{"/workload"}, Cmd: []string{"arg"}, User: "123:456"})

	layers, err := image.Layers()
	if err != nil {
		t.Fatal(err)
	}

	if len(layers) != 2 {
		t.Fatalf("layers=%d, want 2", len(layers))
	}

	for i, layer := range layers {
		reader, err := layer.Uncompressed()
		if err != nil {
			t.Fatal(err)
		}

		archive := tar.NewReader(reader)

		header, err := archive.Next()
		if err != nil {
			reader.Close()
			t.Fatal(err)
		}

		data, err := io.ReadAll(archive)

		reader.Close()

		if err != nil || header.Name != files[i].name || header.Mode != files[i].mode ||
			string(data) != string(files[i].data) {
			t.Fatalf("layer %d: header=%+v data=%q error=%v", i, header, data, err)
		}
	}

	config, err := image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}

	if config.Architecture != runtime.GOARCH || config.OS != "linux" || config.Config.User != "123:456" ||
		len(config.Config.Entrypoint) != 1 ||
		config.Config.Entrypoint[0] != "/workload" ||
		len(config.Config.Cmd) != 1 ||
		config.Config.Cmd[0] != "arg" {
		t.Fatalf("config=%+v", config)
	}
}
