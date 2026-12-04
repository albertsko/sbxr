package oci_test

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/build/oci"
)

func image(t *testing.T) (map[string][]byte, string) {
	t.Helper()

	files := map[string][]byte{"oci-layout": []byte(`{"imageLayoutVersion":"1.0.0"}`)}
	blob := func(data []byte, media string) map[string]any {
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		files["blobs/sha256/"+digest] = data

		return map[string]any{
			"digest": "sha256:" + digest, "size": len(data), "mediaType": "application/vnd.oci.image." + media,
		}
	}
	config := blob([]byte(`{"os":"linux","architecture":"arm64"}`), "config.v1+json")
	layer := blob([]byte("test layer"), "layer.v1.tar+gzip")
	manifest := blob(marshal(t, map[string]any{"layers": []any{layer}, "config": config}), "manifest.v1+json")
	files["index.json"] = marshal(t, map[string]any{"manifests": []any{manifest}})

	return files, fmt.Sprint(manifest["digest"])
}

func marshal(t *testing.T, value any) []byte {
	t.Helper()

	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func archive(t *testing.T, files map[string][]byte, reverse bool, extra *tar.Header) string {
	t.Helper()

	var buffer bytes.Buffer

	writer := tar.NewWriter(&buffer)

	names := slices.Sorted(maps.Keys(files))
	if reverse {
		slices.Reverse(names)
	}

	for index, name := range names {
		header := &tar.Header{}

		header.Name, header.Size, header.Mode = name, int64(len(files[name])), 0o644

		header.ModTime = time.Unix(int64(index), 0)
		if reverse {
			header.ModTime = header.ModTime.Add(time.Second)
		}

		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}

		if _, err := writer.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}

	if extra != nil {
		if err := writer.WriteHeader(extra); err != nil {
			t.Fatal(err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "input.tar")
	if err := os.WriteFile(path, buffer.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestNormalize(t *testing.T) {
	t.Parallel()
	files, want := image(t)

	outputs := make([][]byte, 0, 2)

	for _, reverse := range []bool{false, true} {
		source := archive(t, files, reverse, nil)
		dest := filepath.Join(t.TempDir(), "output.tar")

		digest, err := oci.Normalize("arm64", source, dest)
		if err != nil || digest != want {
			t.Fatalf("normalize = %q, %v, want %q", digest, err, want)
		}

		data, err := os.ReadFile(dest)
		if err != nil {
			t.Fatal(err)
		}

		outputs = append(outputs, data)

		digest, err = oci.Normalize("arm64", dest, "")
		if err != nil || digest != want {
			t.Fatalf("revalidate = %q, %v, want %q", digest, err, want)
		}

		if _, err := oci.Normalize("arm64", source, dest); err == nil {
			t.Fatal("overwrote existing destination")
		}
	}

	if !bytes.Equal(outputs[0], outputs[1]) {
		t.Fatal("normalization depends on input order")
	}
}

func TestRejectArchive(t *testing.T) {
	t.Parallel()

	const (
		arm64            = "arm64"
		unexpectedFile   = "unexpected file"
		unexpectedMember = "unexpected member"
	)

	for _, tt := range []struct {
		name    string
		arch    string
		extra   string
		kind    byte
		corrupt bool
		want    string
	}{
		{"platform", "amd64", "", 0, false, "wrong platform"},
		{"escape", arm64, "../escape", tar.TypeReg, false, unexpectedFile},
		{"traversal", arm64, "../x", tar.TypeReg, false, unexpectedFile},
		{"absolute", arm64, "/index.json", tar.TypeReg, false, unexpectedFile},
		{"symlink", arm64, "link", tar.TypeSymlink, false, unexpectedMember},
		{"device", arm64, "device", tar.TypeChar, false, unexpectedMember},
		{"duplicate", arm64, "index.json", tar.TypeReg, false, unexpectedMember},
		{"directory traversal", arm64, "../x/", tar.TypeDir, false, unexpectedFile},
		{"absolute directory", arm64, "/x/", tar.TypeDir, false, unexpectedFile},
		{"directory collision", arm64, "index.json/", tar.TypeDir, false, unexpectedMember},
		{"corrupt", arm64, "", 0, true, "digest mismatch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			files, _ := image(t)
			if tt.corrupt {
				for name, data := range files {
					if string(data) == "test layer" {
						files[name] = []byte("fake layer")
					}
				}
			}

			var extra *tar.Header
			if tt.extra != "" {
				extra = &tar.Header{}
				extra.Name, extra.Typeflag = tt.extra, tt.kind
			}

			_, err := oci.Normalize(tt.arch, archive(t, files, false, extra), "")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestMetadataAndSharedBlobs(t *testing.T) {
	t.Parallel()

	const validConfig = `{"os":"linux","architecture":"arm64"}`

	for _, tt := range []struct {
		name     string
		config   string
		sizeMode string
		shared   bool
	}{
		{"architecture case", `{"os":"linux","Architecture":"arm64"}`, "", false},
		{"OS case", `{"OS":"linux","architecture":"arm64"}`, "", false},
		{"missing architecture", `{"os":"linux"}`, "", false},
		{"null architecture", `{"os":"linux","architecture":null}`, "", false},
		{"wrong architecture type", `{"os":"linux","architecture":42}`, "", false},
		{"missing size", validConfig, "missing", false},
		{"null size", validConfig, "null", false},
		{"case size", validConfig, "case", false},
		{"string size", validConfig, "string", false},
		{"shared blob", validConfig, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			files := map[string][]byte{"oci-layout": []byte(`{"imageLayoutVersion":"1.0.0"}`)}
			blob := func(data []byte, media string) map[string]any {
				digest := fmt.Sprintf("%x", sha256.Sum256(data))
				files["blobs/sha256/"+digest] = data

				return map[string]any{
					"digest": "sha256:" + digest, "size": len(data), "mediaType": "application/vnd.oci.image." + media,
				}
			}
			config := blob([]byte(tt.config), "config.v1+json")

			layerData := []byte{}
			if tt.shared {
				layerData = []byte(tt.config)
			}

			layer := blob(layerData, "layer.v1.tar+gzip")

			switch tt.sizeMode {
			case "missing":
				delete(layer, "size")
			case "null":
				layer["size"] = nil
			case "case":
				delete(layer, "size")
				layer["Size"] = 0
			case "string":
				layer["size"] = "0"
			}

			manifest := blob(marshal(t, map[string]any{"config": config, "layers": []any{layer}}), "manifest.v1+json")
			files["index.json"] = marshal(t, map[string]any{"manifests": []any{manifest}})
			dest := filepath.Join(t.TempDir(), "normalized.tar")

			_, err := oci.Normalize("arm64", archive(t, files, false, nil), dest)
			if !tt.shared {
				if err == nil {
					t.Fatal("accepted malformed metadata")
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if _, err := oci.Normalize("arm64", dest, ""); err != nil {
				t.Fatalf("shared blob revalidation: %v", err)
			}

			data, err := os.ReadFile(dest)
			if err != nil {
				t.Fatal(err)
			}

			reader := tar.NewReader(bytes.NewReader(data))
			canonical := make(map[string][]byte)

			for range 4 { // Two unique blobs and two metadata members.
				header, err := reader.Next()
				if err != nil {
					t.Fatal(err)
				}

				content, err := io.ReadAll(reader)
				if err != nil {
					t.Fatal(err)
				}

				canonical[header.Name] = content
			}

			canonical["manifest.json"] = []byte("{}")
			if _, err := oci.Normalize("arm64", archive(t, canonical, false, nil), ""); err == nil {
				t.Fatal("accepted unrelated member beside shared blob")
			}
		})
	}
}

func TestSafeDirectories(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"./", ".", "blobs/", "./blobs/sha256/"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			files, _ := image(t)
			header := &tar.Header{}
			header.Name, header.Typeflag = name, tar.TypeDir

			dest := filepath.Join(t.TempDir(), "normalized.tar")
			if _, err := oci.Normalize("arm64", archive(t, files, false, header), dest); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDirectoryBeforeFileCollision(t *testing.T) {
	t.Parallel()

	var data bytes.Buffer

	writer := tar.NewWriter(&data)

	for _, kind := range []byte{tar.TypeDir, tar.TypeReg} {
		header := &tar.Header{}

		header.Name, header.Typeflag = "index.json", kind
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	source := filepath.Join(t.TempDir(), "input.tar")
	if err := os.WriteFile(source, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := oci.Normalize("arm64", source, ""); err == nil || !strings.Contains(err.Error(), "unexpected member") {
		t.Fatalf("directory/file collision: %v", err)
	}
}
