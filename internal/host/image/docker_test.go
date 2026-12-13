package image

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func dockerFixture(t *testing.T, arch string, base []byte) (files, dockerImage) {
	t.Helper()

	top := pack(t, files{".wh.old": nil})
	cfg := fmt.Sprintf(`{"architecture":%q,"os":"linux","config":{"Cmd":["run"]},
		"rootfs":{"type":"layers","diff_ids":["sha256:%x","sha256:%x"]}}`,
		arch, sha256.Sum256(base), sha256.Sum256(top))
	img := dockerImage{
		Config: fmt.Sprintf("%x.json", sha256.Sum256([]byte(cfg))),
		Layers: []string{"base/layer.tar", "top/layer.tar"},
	}

	return files{
		"manifest.json": encode(t, []dockerImage{img}),
		img.Config:      []byte(cfg),
		img.Layers[0]:   base,
		img.Layers[1]:   top,
	}, img
}

func TestDockerSave(t *testing.T) {
	t.Parallel()

	f, img := dockerFixture(t, runtime.GOARCH, pack(t, files{"old": []byte("hello")}))
	src := pack(t, f)

	a, err := OpenArchive(bytes.NewBuffer(src), int64(len(src)))
	if err != nil {
		t.Fatal(err)
	}

	defer a.Close()

	wantID := "sha256:" + strings.TrimSuffix(img.Config, ".json")
	if a.Digest != wantID || a.Architecture != runtime.GOARCH || !reflect.DeepEqual(a.Process.Cmd, []string{"run"}) {
		t.Fatalf("unexpected metadata: %+v", a)
	}

	var got [][]byte

	err = a.StreamLayers(func(r io.Reader) error {
		data, err := io.ReadAll(r)
		if err != nil {
			return fmt.Errorf("read layer: %w", err)
		}

		got = append(got, data)

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, [][]byte{f[img.Layers[0]], f[img.Layers[1]]}) {
		t.Fatal("Docker layer order or contents changed")
	}
}

func TestDockerSaveBlobs(t *testing.T) {
	t.Parallel()

	f, d := fixture(t, runtime.GOARCH, pack(t, files{"old": nil}), "")
	path := func(d descriptor) string { return "blobs/sha256/" + strings.TrimPrefix(d.Digest, "sha256:") }

	var m manifest
	if err := json.Unmarshal(f[path(d)], &m); err != nil {
		t.Fatal(err)
	}

	img := dockerImage{Config: path(m.Config)}
	for _, desc := range m.Layers {
		img.Layers = append(img.Layers, path(desc))
	}

	delete(f, layoutFile)
	delete(f, indexFile)
	f["manifest.json"] = encode(t, []dockerImage{img})

	a, err := OpenArchive(bytes.NewReader(pack(t, f)), 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	defer a.Close()

	if a.Digest != m.Config.Digest {
		t.Fatalf("got Docker image ID %s, want %s", a.Digest, m.Config.Digest)
	}

	f[img.Layers[1]][4] ^= 1 // The gzip timestamp does not affect the diff ID.
	reject(t, f, 1<<20, "layer digest mismatch")
}

func TestRejectDockerSave(t *testing.T) {
	t.Parallel()

	const limit = 1 << 20

	base := pack(t, files{"removed": nil})
	f, _ := dockerFixture(t, "s390x", base)
	reject(t, f, limit, "no compatible")

	f, img := dockerFixture(t, runtime.GOARCH, base)
	f["manifest.json"] = encode(t, []dockerImage{img, img})
	reject(t, f, limit, "multiple compatible")
	f["manifest.json"] = encode(t, []dockerImage{{Config: img.Config, Layers: img.Layers[:1]}})
	reject(t, f, limit, "invalid image layer list")
	f["manifest.json"] = encode(t, []dockerImage{img})
	f[layoutFile] = []byte("{}")
	reject(t, f, limit, "unsupported OCI layout")
	delete(f, layoutFile)
	f[img.Layers[0]][0] ^= 1
	reject(t, f, limit, "diff ID")
	delete(f, img.Layers[0])
	reject(t, f, limit, "missing or truncated")
	f[img.Config] = []byte("{}")
	reject(t, f, limit, "digest mismatch")
}
