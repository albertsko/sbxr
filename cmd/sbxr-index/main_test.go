package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestIndex(t *testing.T) {
	t.Parallel()

	arm, first := fixture(t, "arm64", "")
	amd, second := fixture(t, "amd64", "")
	out := filepath.Join(t.TempDir(), "output")

	if err := run([]string{arm, amd, out}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(out, "index.json"))
	if err != nil {
		t.Fatal(err)
	}

	var index v1.IndexManifest
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}

	if index.SchemaVersion != 2 || index.MediaType != types.OCIImageIndex ||
		!reflect.DeepEqual(index.Manifests, []v1.Descriptor{first, second}) {
		t.Fatalf("unexpected index: %+v", index)
	}

	digest, err := os.ReadFile(filepath.Join(out, "digest"))
	if err != nil {
		t.Fatal(err)
	}

	if string(digest) != fmt.Sprintf("sha256:%x\n", sha256.Sum256(data)) {
		t.Fatalf("digest does not identify index.json: %q", digest)
	}
}

func TestRejectInvalidImage(t *testing.T) {
	t.Parallel()

	arm, _ := fixture(t, "arm64", "")

	for _, fault := range []string{
		"duplicate child", "duplicate entry", "platform", "config platform", "manifest size",
		"manifest hash", "config size", "config hash", "layer size", "layer hash", "missing layer", "multiple children",
		"base hash", "invalid gzip", "reversed diff IDs", "missing diff ID", "wrong media type",
	} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()

			amd, _ := fixture(t, "amd64", fault)
			if fault == "duplicate child" {
				amd = arm
			}

			out := t.TempDir()
			if err := run([]string{arm, amd, out}); err == nil {
				t.Fatal("accepted invalid archive")
			}

			files, err := os.ReadDir(out)
			if err != nil || len(files) != 0 {
				t.Fatalf("unexpected output: %v, %v", files, err)
			}
		})
	}
}

func fixture(t *testing.T, arch, fault string) (string, v1.Descriptor) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "image.tar")

	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	writer := tar.NewWriter(file)

	for _, name := range []string{"blobs/", "blobs/sha256/"} {
		if err := writer.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir}); err != nil {
			t.Fatal(err)
		}
	}

	write := func(name string, data []byte) {
		if err := writer.WriteHeader(&tar.Header{Name: name, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}

		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}

	blob := func(name string, media types.MediaType, data []byte) v1.Descriptor {
		hash := v1.Hash{Algorithm: "sha256", Hex: fmt.Sprintf("%x", sha256.Sum256(data))}
		desc := v1.Descriptor{MediaType: media, Digest: hash, Size: int64(len(data))}

		if fault == name+" size" {
			desc.Size++
		}

		if fault == name+" hash" {
			data[len(data)-1] ^= 1
		}

		if fault != "missing "+name {
			write("blobs/sha256/"+hash.Hex, data)
		}

		return desc
	}

	encode := func(value any) []byte {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}

		return data
	}

	layers := make([]v1.Descriptor, 0, 3)
	config := v1.ConfigFile{OS: "linux", Architecture: arch, RootFS: v1.RootFS{Type: "layers"}}

	for _, name := range []string{"base", "layer", "packages"} {
		var compressed bytes.Buffer

		stream := gzip.NewWriter(&compressed)
		if _, err := stream.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}

		if err := stream.Close(); err != nil {
			t.Fatal(err)
		}

		data := compressed.Bytes()
		if fault == "invalid gzip" && name == "layer" {
			data = []byte(name)
		}

		layers = append(layers, blob(name, types.OCILayer, data))
		diffID := v1.Hash{Algorithm: "sha256", Hex: fmt.Sprintf("%x", sha256.Sum256([]byte(name)))}
		config.RootFS.DiffIDs = append(config.RootFS.DiffIDs, diffID)
	}

	switch fault {
	case "config platform":
		config.Architecture = "arm64"
	case "reversed diff IDs":
		ids := config.RootFS.DiffIDs
		ids[0], ids[2] = ids[2], ids[0]
	case "missing diff ID":
		config.RootFS.DiffIDs = config.RootFS.DiffIDs[:2]
	case "wrong media type":
		layers[0].MediaType = types.OCIUncompressedLayer
	}

	manifest := v1.Manifest{
		SchemaVersion: 2, MediaType: types.OCIManifestSchema1,
		Config: blob("config", types.OCIConfigJSON, encode(config)), Layers: layers,
	}
	child := blob("manifest", types.OCIManifestSchema1, encode(manifest))
	child.Platform = &v1.Platform{OS: "linux", Architecture: arch}

	if fault == "platform" {
		child.Platform.OS = "darwin"
	}

	index := v1.IndexManifest{SchemaVersion: 2, MediaType: types.OCIImageIndex, Manifests: []v1.Descriptor{child}}
	if fault == "multiple children" {
		index.Manifests = append(index.Manifests, child)
	}

	write("index.json", encode(index))

	if fault == "duplicate entry" {
		write("index.json", encode(index))
	}

	write("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	return path, child
}
