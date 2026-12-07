package fixture

import (
	"archive/tar"
	"bytes"
	"io"
	"log"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

const linuxOS = "linux"

type imageFile struct {
	name string
	mode int64
	data []byte
}

func buildImage(t *testing.T, files []imageFile, process v1.Config) v1.Image {
	t.Helper()

	image := empty.Image

	for _, file := range files {
		var data bytes.Buffer

		archive := tar.NewWriter(&data)
		//nolint:exhaustruct_v5 // Fixtures use regular files with default ownership and timestamps.
		if err := archive.WriteHeader(
			&tar.Header{Name: file.name, Mode: file.mode, Size: int64(len(file.data))},
		); err != nil {
			t.Fatal(err)
		}

		if _, err := archive.Write(file.data); err != nil {
			t.Fatal(err)
		}

		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}

		layer, err := tarball.LayerFromOpener(
			func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data.Bytes())), nil },
		)
		if err != nil {
			t.Fatal(err)
		}

		image, err = mutate.AppendLayers(image, layer)
		if err != nil {
			t.Fatal(err)
		}
	}

	config, err := image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}

	config.Architecture, config.OS = runtime.GOARCH, linuxOS
	config.Config = process

	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		t.Fatal(err)
	}

	return image
}

func publishImage(t *testing.T, image v1.Image) (string, func()) {
	t.Helper()

	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)

	ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://") + "/fixture:latest")
	if err != nil {
		t.Fatal(err)
	}

	if err := remote.Write(ref, image, remote.WithContext(t.Context())); err != nil {
		t.Fatal(err)
	}

	return ref.Name(), server.Close
}

// ArchiveImage publishes an OCI image from a local root filesystem tar archive.
func ArchiveImage(t *testing.T, archive []byte, process v1.Config) (string, func()) {
	t.Helper()

	layer, err := tarball.LayerFromOpener(
		func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(archive)), nil },
	)
	if err != nil {
		t.Fatal(err)
	}

	image, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}

	config, err := image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}

	config.Architecture, config.OS = runtime.GOARCH, linuxOS
	config.Config = process

	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		t.Fatal(err)
	}

	return publishImage(t, image)
}
