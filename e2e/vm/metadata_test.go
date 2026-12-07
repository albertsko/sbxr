package vm_test

import (
	"archive/tar"
	"io"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/fixture"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func TestMetadataCaseVariantsHaveDistinctBytes(t *testing.T) {
	t.Parallel()

	ref, shutdown := fixture.MetadataImage(t)
	defer shutdown()

	reference, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}

	image, err := remote.Image(reference, remote.WithContext(t.Context()))
	if err != nil {
		t.Fatal(err)
	}

	layers, err := image.Layers()
	if err != nil {
		t.Fatal(err)
	}

	values := map[string]string{}

	for _, layer := range layers {
		stream, err := layer.Uncompressed()
		if err != nil {
			t.Fatal(err)
		}

		reader := tar.NewReader(stream)
		for {
			header, err := reader.Next()
			if err == io.EOF {
				break
			}

			if err != nil {
				t.Fatal(err)
			}

			if header.Name == "metadata/Case" || header.Name == "metadata/case" {
				data, err := io.ReadAll(reader)
				if err != nil {
					t.Fatal(err)
				}

				values[header.Name] = string(data)
			}
		}

		stream.Close()
	}

	if values["metadata/Case"] != "UPR" || values["metadata/case"] != "low" {
		t.Fatalf("case variants: %v", values)
	}
}
