package image

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

type files map[string][]byte

func pack(t *testing.T, entries files) []byte {
	t.Helper()

	var out bytes.Buffer

	w := tar.NewWriter(&out)

	for name, data := range entries {
		if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}

		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return out.Bytes()
}

func (f files) add(kind string, data []byte) descriptor {
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	size := int64(len(data))
	f["blobs/sha256/"+sum] = data

	return descriptor{MediaType: kind, Digest: "sha256:" + sum, Size: &size}
}

func encode(t *testing.T, obj any) []byte {
	t.Helper()

	data, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

const (
	layoutFile = "oci-layout"
	indexFile  = "index.json"
)

func fixture(t *testing.T, arch string, plain []byte, diff string) (files, descriptor) {
	t.Helper()

	f := files{layoutFile: []byte(`{"imageLayoutVersion":"1.0.0"}`)}

	var gz bytes.Buffer

	w := gzip.NewWriter(&gz)
	w.Write(plain)
	w.Close()

	z, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}

	defer z.Close()

	top := pack(t, files{".wh.removed": nil})
	layers := []descriptor{
		f.add(layerType, plain),
		f.add(layerType+"+gzip", gz.Bytes()),
		f.add(layerType+"+zstd", z.EncodeAll(top, nil)),
	}

	if diff == "" {
		diff = layers[0].Digest
	}

	cfg := fmt.Sprintf(`{"architecture":%q,"os":"linux","config":{
		"Entrypoint":["/start"],"Cmd":["arg"],"Env":["A=B"],"User":"1:2",
		"WorkingDir":"/work","StopSignal":"SIGQUIT"},
		"rootfs":{"type":"layers","diff_ids":[%q,%q,"sha256:%x"]}}`,
		arch, diff, layers[0].Digest, sha256.Sum256(top))
	m := manifest{Version: 2, Config: f.add(configType, []byte(cfg)), Layers: layers}
	d := f.add(manifestType, encode(t, m))
	f[indexFile] = encode(t, index{Version: 2, Manifests: []descriptor{d}})

	return f, d
}

func TestOpenArchive(t *testing.T) {
	t.Parallel()

	base := pack(t, files{"removed": []byte("hello")})
	f, d := fixture(t, runtime.GOARCH, base, "")
	foreign := descriptor{MediaType: manifestType, Platform: &platform{OS: "linux", Architecture: "s390x"}}
	nested := f.add(indexType, f[indexFile])
	f[indexFile] = encode(t, index{Version: 2, Manifests: []descriptor{foreign, nested}})
	src := pack(t, f)

	a, err := OpenArchive(bytes.NewBuffer(src), int64(len(src)))
	if err != nil {
		t.Fatal(err)
	}

	defer a.Close()

	want := Process{
		Entrypoint: []string{"/start"}, Cmd: []string{"arg"}, Env: []string{"A=B"},
		User: "1:2", WorkingDir: "/work", StopSignal: "SIGQUIT",
	}
	if a.Digest != d.Digest || a.Architecture != runtime.GOARCH || !reflect.DeepEqual(a.Process, want) {
		t.Fatalf("unexpected metadata: %+v", a)
	}

	stop := errors.New("installer stopped")
	if err := a.StreamLayers(func(io.Reader) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("installer failure: %v", err)
	}

	var got [][]byte

	err = a.StreamLayers(func(r io.Reader) error {
		body, err := io.ReadAll(r)
		if err != nil {
			return fmt.Errorf("read layer: %w", err)
		}

		got = append(got, body)

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, [][]byte{base, base, pack(t, files{".wh.removed": nil})}) {
		t.Fatal("layer order or contents changed")
	}
}

func reject(t *testing.T, f files, limit int64, reason string) {
	t.Helper()

	a, err := OpenArchive(bytes.NewReader(pack(t, f)), limit)
	if err == nil {
		a.Close()
		t.Fatal("accepted invalid image")
	}

	if !strings.Contains(err.Error(), reason) {
		t.Fatalf("want %q, got %v", reason, err)
	}
}

func TestRejectArchive(t *testing.T) {
	t.Parallel()

	const limit = 1 << 20

	base := pack(t, files{"file": nil})
	f, _ := fixture(t, "s390x", base, "")
	reject(t, f, limit, "no compatible")

	f, _ = fixture(t, runtime.GOARCH, base, "wrong")
	reject(t, f, limit, "diff ID")

	f, d := fixture(t, runtime.GOARCH, base, "")
	reject(t, f, int64(len(pack(t, f)))-1, "size limit")

	other, second := fixture(t, runtime.GOARCH, pack(t, files{"other": nil}), "")
	maps.Copy(f, other)

	f[indexFile] = encode(t, index{Version: 2, Manifests: []descriptor{d, second}})
	reject(t, f, limit, "multiple compatible")

	f[indexFile] = encode(t, index{Version: 2, Manifests: []descriptor{d}})
	key := fmt.Sprintf("blobs/sha256/%x", sha256.Sum256(base))
	f[key][0] ^= 1
	reject(t, f, limit, "layer digest mismatch")
	delete(f, key)
	reject(t, f, limit, "missing or wrong size")

	f["./index.json"] = f[indexFile]
	reject(t, f, limit, "duplicate")
	delete(f, "./index.json")
	f["../escape"] = nil
	reject(t, f, limit, "invalid archive entry")
}

func TestRejectExpansion(t *testing.T) {
	t.Parallel()

	f, _ := fixture(t, runtime.GOARCH, make([]byte, 1<<20), "")
	reject(t, f, int64(len(pack(t, f))), "uncompressed layers")
}
