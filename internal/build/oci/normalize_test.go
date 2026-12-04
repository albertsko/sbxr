package oci_test

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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

	for _, name := range names {
		header := &tar.Header{}

		header.Name, header.Size, header.Mode = name, int64(len(files[name])), 0o644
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
