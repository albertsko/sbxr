package fixture

import (
	"archive/tar"
	"bytes"
	"io"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// MetadataImage exercises filesystem semantics through an executable scratch image.
func MetadataImage(t *testing.T) (string, func()) {
	t.Helper()
	image := workloadImage(t)
	//nolint:exhaustruct_v5 // The tar fixture intentionally specifies only relevant metadata.
	layers := [][]tar.Header{
		{
			{Name: "metadata", Typeflag: tar.TypeDir, Mode: 0o755},
			{
				Name: "metadata/owned",
				Mode: 0o4751,
				Uid:  123,
				Gid:  456,
				Size: 3,
				PAXRecords: map[string]string{
					"SCHILY.xattr.user.bytes":          "a\x00b",
					"SCHILY.xattr.security.capability": "\x01\x00\x00\x02\x00\x04\x00\x00" + string(make([]byte, 12)),
				},
			},
			{Name: "metadata/hard", Typeflag: tar.TypeLink, Linkname: "metadata/owned"},
			{Name: "metadata/device", Mode: 0o600, Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3},
			{Name: "metadata/block", Mode: 0o600, Typeflag: tar.TypeBlock, Devmajor: 7, Devminor: 9},
			{Name: "metadata/Case", Mode: 0o644, Size: 3},
			{Name: "metadata/case", Mode: 0o644, Size: 3},
			{Name: "metadata/gone", Mode: 0o644, Size: 3},
			{Name: "metadata/opaque", Typeflag: tar.TypeDir, Mode: 0o755},
			{Name: "metadata/opaque/lower", Mode: 0o644, Size: 3},
		},
		{
			{Name: "metadata/opaque/upper", Mode: 0o644, Size: 3},
			{Name: "metadata/opaque/.wh..wh..opq", Mode: 0o600},
			{Name: "metadata/.wh.gone", Mode: 0o600},
		},
	}
	for _, headers := range layers {
		image = appendMetadataLayer(t, image, headers)
	}

	return publishImage(t, image)
}

func appendMetadataLayer(t *testing.T, image v1.Image, headers []tar.Header) v1.Image {
	t.Helper()

	var data bytes.Buffer

	archive := tar.NewWriter(&data)
	for _, header := range headers {
		if err := archive.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}

		if header.Size != 0 {
			content := "abc"

			switch header.Name {
			case "metadata/Case":
				content = "UPR"
			case "metadata/case":
				content = "low"
			}

			if _, err := archive.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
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

	return image
}
