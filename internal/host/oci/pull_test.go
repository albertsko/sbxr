package oci_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/oci"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/klauspost/compress/zstd"
)

type resource struct {
	body  []byte
	media string
}

type registry struct {
	objects   map[string]resource
	config    map[string]any
	manifest  map[string]any
	index     map[string]any
	layers    [][]byte
	diffIDs   []string
	media     []string
	blocked   chan struct{}
	excess    bool
	tagReads  atomic.Int64
	blobReads atomic.Int64
}

func digest(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

func (r *registry) add(t *testing.T, value any, media string, manifest bool) map[string]any {
	t.Helper()

	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}

	kind := "blobs/"
	if manifest {
		kind = "manifests/"
	}

	r.objects["/v2/image/"+kind+digest(b)] = resource{b, media}

	return map[string]any{digestKey: digest(b), sizeKey: len(b), mediaKey: media}
}

const (
	digestKey = "digest"
	sizeKey   = "size"
	mediaKey  = "mediaType"
	archKey   = "architecture"
	linuxOS   = "linux"
	configKey = "config"

	manifestType = "application/vnd.oci.image.manifest.v1+json"
	indexType    = "application/vnd.oci.image.index.v1+json"
	configType   = "application/vnd.oci.image.config.v1+json"
	tarType      = "application/vnd.oci.image.layer.v1.tar"
)

func fixture(t *testing.T) *registry {
	t.Helper()

	r := &registry{objects: map[string]resource{}}

	for i, media := range []string{tarType + "+gzip", tarType + "+zstd", tarType} {
		var plain bytes.Buffer

		tw := tar.NewWriter(&plain)

		content := fmt.Sprintf("layer %d", i)
		if err := tw.WriteHeader(
			&tar.Header{Name: fmt.Sprintf("file%d", i), Mode: 0o644, Size: int64(len(content))},
		); err != nil {
			t.Fatal(err)
		}

		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}

		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}

		raw := plain.Bytes()
		r.diffIDs = append(r.diffIDs, digest(raw))

		switch i {
		case 0:
			var compressed bytes.Buffer

			gz := gzip.NewWriter(&compressed)
			if _, err := gz.Write(raw); err != nil {
				t.Fatal(err)
			}

			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}

			raw = compressed.Bytes()
		case 1:
			enc, err := zstd.NewWriter(nil)
			if err != nil {
				t.Fatal(err)
			}

			raw = enc.EncodeAll(raw, nil)
			enc.Close()
		}

		r.layers = append(r.layers, raw)
		r.media = append(r.media, media)
	}

	layers := make([]any, 0, len(r.layers))
	diffs := make([]string, 0, len(r.layers))

	for i, b := range r.layers {
		r.objects["/v2/image/blobs/"+digest(b)] = resource{b, r.media[i]}
		layers = append(layers, map[string]any{digestKey: digest(b), sizeKey: len(b), mediaKey: r.media[i]})
		diffs = append(diffs, r.diffIDs[i])
	}

	r.config = map[string]any{
		archKey:  "arm64",
		"os":     linuxOS,
		"rootfs": map[string]any{"type": "layers", "diff_ids": diffs},
		configKey: map[string]any{
			"Entrypoint": []string{"/probe"},
			"Cmd":        []string{"x y"},
			"Env":        []string{"A=b c"},
			"WorkingDir": "/work",
			"User":       "123:456",
			"StopSignal": "SIGQUIT",
		},
	}
	r.manifest = map[string]any{
		"schemaVersion": 2,
		mediaKey:        manifestType,
		configKey:       r.add(t, r.config, configType, false),
		"layers":        layers,
	}
	arm := r.add(t, r.manifest, manifestType, true)
	arm["platform"] = map[string]any{"os": linuxOS, archKey: "arm64"}
	other := map[string]any{
		mediaKey:   manifestType,
		digestKey:  digest([]byte("other")),
		sizeKey:    5,
		"platform": map[string]any{"os": linuxOS, archKey: "amd64"},
	}
	r.index = map[string]any{"schemaVersion": 2, mediaKey: indexType, "manifests": []any{other, arm}}
	r.tag(t, r.index, indexType)

	return r
}

func (r *registry) tag(t *testing.T, value any, media string) {
	t.Helper()
	desc := r.add(t, value, media, true)
	r.objects["/v2/image/manifests/latest"] = r.objects["/v2/image/manifests/"+desc[digestKey].(string)]
}

func (r *registry) serve(t *testing.T) string {
	t.Helper()

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/blobs/") {
			r.blobReads.Add(1)
		}

		if req.URL.Path == "/v2/image/manifests/latest" {
			r.tagReads.Add(1)
		}

		if req.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusOK)
			return
		}

		obj, ok := r.objects[req.URL.Path]
		if !ok {
			http.NotFound(w, req)
			return
		}

		if r.blocked != nil && req.URL.Path == "/v2/image/blobs/"+digest(r.layers[0]) {
			w.WriteHeader(http.StatusOK)

			body := obj.body[:1]
			if r.excess {
				body = append(bytes.Clone(obj.body), 0)
			}

			_, _ = w.Write(body)
			w.(http.Flusher).Flush()
			close(r.blocked)
			<-req.Context().Done()

			return
		}

		w.Header().Set("Content-Type", obj.media)
		w.Header().Set("Docker-Content-Digest", digest(obj.body))
		_, _ = w.Write(obj.body)
	}))
	t.Cleanup(s.Close)

	return strings.TrimPrefix(s.URL, "http://") + "/image:latest"
}

func TestPullSelectsNativeManifest(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	ref := r.serve(t)

	got, _, err := oci.Pull(t.Context(), t.TempDir(), ref, "arm64")
	if err != nil {
		t.Fatal(err)
	}

	b, _ := json.Marshal(r.manifest)

	want := vm.Image{
		Ref:    ref,
		Digest: digest(b),
		Config: vm.ImageConfig{
			Entrypoint: []string{"/probe"},
			Cmd:        []string{"x y"},
			Env:        []string{"A=b c"},
			WorkingDir: "/work",
			User:       "123:456",
			StopSignal: "SIGQUIT",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("image = %#v, want %#v", got, want)
	}

	if got := r.tagReads.Load(); got != 1 {
		t.Fatalf("tag resolved %d times, want once", got)
	}
}

func TestPullCachesLayersInOrder(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	cache := t.TempDir()

	_, layers, err := oci.Pull(t.Context(), cache, r.serve(t), "arm64")
	if err != nil {
		t.Fatal(err)
	}

	if len(layers) != len(r.layers) {
		t.Fatalf("got %d layers, want %d", len(layers), len(r.layers))
	}

	for i, b := range r.layers {
		want := proto.Layer{Digest: digest(b), DiffID: r.diffIDs[i], MediaType: r.media[i], Size: int64(len(b))}
		if layers[i] != want {
			t.Fatalf("layer %d = %#v, want %#v", i, layers[i], want)
		}

		got, err := os.ReadFile(filepath.Join(cache, "blobs", "sha256", strings.TrimPrefix(digest(b), "sha256:")))
		if err != nil || !bytes.Equal(got, b) {
			t.Fatalf("cached layer %d = %q, %v", i, got, err)
		}
	}
}

func TestPullRejectsInvalidImage(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		change func(*registry)
	}{
		{"foreign_arch", func(r *registry) { r.config[archKey] = "amd64" }},
		{"missing_arch", func(r *registry) { delete(r.config, archKey) }},
		{"foreign_os", func(r *registry) { r.config["os"] = "windows" }},
		{"missing_os", func(r *registry) { delete(r.config, "os") }},
		{"diff_count", func(r *registry) { r.config["rootfs"].(map[string]any)["diff_ids"] = []string{} }},
		{
			"extra_diff",
			func(r *registry) { r.config["rootfs"].(map[string]any)["diff_ids"] = append(r.diffIDs, r.diffIDs[0]) },
		},
		{"rootfs_type", func(r *registry) { r.config["rootfs"].(map[string]any)["type"] = "unknown" }},
		{"diff_digest", func(r *registry) {
			r.config["rootfs"].(map[string]any)["diff_ids"] = []string{"sha256:abc", r.diffIDs[1], r.diffIDs[2]}
		}},
		{"layer_type", func(r *registry) {
			r.manifest["layers"].([]any)[0].(map[string]any)[mediaKey] = "application/octet-stream"
		}},
		{"layer_size", func(r *registry) { r.manifest["layers"].([]any)[0].(map[string]any)[sizeKey] = 1 }},
		{"schema", func(r *registry) { r.manifest["schemaVersion"] = 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := fixture(t)
			tc.change(r)
			r.manifest[configKey] = r.add(t, r.config, configType, false)
			r.tag(t, r.manifest, manifestType)

			_, _, err := oci.Pull(t.Context(), t.TempDir(), r.serve(t), "arm64")
			if err == nil {
				t.Fatal("invalid image accepted")
			}
		})
	}
}

func TestPullRejectsDescriptorMismatch(t *testing.T) {
	t.Parallel()

	for _, target := range []string{"child_size", "child_type", "config_size", "config_type"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			r := fixture(t)
			if strings.HasPrefix(target, configKey) {
				d := r.manifest[configKey].(map[string]any)
				if target == "config_size" {
					d[sizeKey] = 1
				} else {
					d[mediaKey] = tarType
				}

				r.tag(t, r.manifest, manifestType)
			} else {
				d := r.index["manifests"].([]any)[1].(map[string]any)
				if target == "child_size" {
					d[sizeKey] = 1
				} else {
					d[mediaKey] = tarType
				}

				r.tag(t, r.index, indexType)
			}

			_, _, err := oci.Pull(t.Context(), t.TempDir(), r.serve(t), "arm64")
			if err == nil {
				t.Fatal("descriptor mismatch accepted")
			}
		})
	}
}

func TestPullReusesVerifiedCache(t *testing.T) {
	t.Parallel()
	r := fixture(t)

	cache := t.TempDir()
	for _, b := range r.layers {
		path := filepath.Join(cache, "blobs", "sha256", strings.TrimPrefix(digest(b), "sha256:"))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}

		delete(r.objects, "/v2/image/blobs/"+digest(b))
	}

	_, _, err := oci.Pull(t.Context(), cache, r.serve(t), "arm64")
	if err != nil {
		t.Fatalf("verified cached bytes not reused: %v", err)
	}
}

func TestPullRepairsDamagedCacheConcurrently(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	cache := t.TempDir()

	path := filepath.Join(cache, "blobs", "sha256", strings.TrimPrefix(digest(r.layers[0]), "sha256:"))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	damaged := bytes.Repeat([]byte("x"), len(r.layers[0]))
	if err := os.WriteFile(path, damaged, 0o600); err != nil {
		t.Fatal(err)
	}

	ref := r.serve(t)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, _, err := oci.Pull(t.Context(), cache, ref, "arm64")
			if err != nil {
				t.Error(err)
			}
		})
	}

	wg.Wait()

	for _, b := range r.layers {
		got, err := os.ReadFile(filepath.Join(cache, "blobs", "sha256", strings.TrimPrefix(digest(b), "sha256:")))
		if err != nil || !bytes.Equal(got, b) {
			t.Fatalf("cache not repaired: %v", err)
		}
	}

	wantNoTemporaryBlobs(t, cache)
}

func TestPullDoesNotPublishCorruptBlob(t *testing.T) {
	const manifestTarget = "manifest"

	t.Parallel()

	for _, target := range []string{"layer", configKey, manifestTarget} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			r := fixture(t)
			path := "/v2/image/blobs/" + digest(r.layers[0])

			switch target {
			case configKey:
				path = "/v2/image/blobs/" + r.manifest[configKey].(map[string]any)[digestKey].(string)
			case manifestTarget:
				path = "/v2/image/manifests/" + r.index["manifests"].([]any)[1].(map[string]any)[digestKey].(string)
			}

			obj := r.objects[path]
			original := obj.body

			switch target {
			case configKey:
				obj.body = bytes.Replace(original, []byte("/probe"), []byte("/pr0be"), 1)
			case manifestTarget:
				obj.body = bytes.Clone(original)

				i := bytes.Index(obj.body, []byte("sha256:")) + len("sha256:")
				if obj.body[i] == '0' {
					obj.body[i] = '1'
				} else {
					obj.body[i] = '0'
				}
			default:
				obj.body = bytes.Repeat([]byte("x"), len(original))
			}

			if len(obj.body) != len(original) || bytes.Equal(obj.body, original) {
				t.Fatal("corruption must change bytes without changing size")
			}

			if target != "layer" && !json.Valid(obj.body) {
				t.Fatal("corruption fixture must preserve valid JSON")
			}

			r.objects[path] = obj
			cache := t.TempDir()

			_, _, err := oci.Pull(t.Context(), cache, r.serve(t), "arm64")
			if err == nil {
				t.Fatal("corrupt content accepted")
			}

			if target == configKey && !strings.Contains(err.Error(), "error verifying sha256 checksum") {
				t.Fatalf("expected digest rejection, got %v", err)
			}

			if target == manifestTarget && !strings.Contains(err.Error(), "does not match requested digest") {
				t.Fatalf("expected digest rejection, got %v", err)
			}

			_, err = os.Stat(
				filepath.Join(cache, "blobs", "sha256", strings.TrimPrefix(digest(r.layers[0]), "sha256:")),
			)
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("corrupt blob published: %v", err)
			}

			wantNoTemporaryBlobs(t, cache)
		})
	}
}

func TestPullCancellationMidStream(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	r.blocked = make(chan struct{})
	cache := t.TempDir()
	ref := r.serve(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)

	go func() { _, _, err := oci.Pull(ctx, cache, ref, "arm64"); done <- err }()

	select {
	case <-r.blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not start")
	}

	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled pull: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled download did not stop")
	}

	_, err := os.Stat(filepath.Join(cache, "blobs", "sha256", strings.TrimPrefix(digest(r.layers[0]), "sha256:")))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial blob published: %v", err)
	}

	wantNoTemporaryBlobs(t, cache)
}

func wantNoTemporaryBlobs(t *testing.T, cache string) {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join(cache, "blobs", "sha256", ".pull-*"))
	if err != nil || len(paths) != 0 {
		t.Fatalf("temporary blobs remain: %v, %v", paths, err)
	}
}

func TestPullMissingIndexPlatform(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	delete(r.index["manifests"].([]any)[1].(map[string]any), "platform")
	r.tag(t, r.index, indexType)

	_, _, err := oci.Pull(t.Context(), t.TempDir(), r.serve(t), "arm64")
	if err == nil {
		t.Fatal("missing platform accepted")
	}
}

func TestPullRejectsIndexSchema(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	r.index["schemaVersion"] = 1
	r.tag(t, r.index, indexType)

	_, _, err := oci.Pull(t.Context(), t.TempDir(), r.serve(t), "arm64")
	if err == nil {
		t.Fatal("invalid index schema accepted")
	}
}

func TestPullDigestReference(t *testing.T) {
	t.Parallel()

	for _, index := range []bool{false, true} {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			t.Parallel()
			r := fixture(t)
			manifestBytes, _ := json.Marshal(r.manifest)
			requested := digest(manifestBytes)

			if index {
				b, _ := json.Marshal(r.index)
				requested = digest(b)
			}

			ref := strings.TrimSuffix(r.serve(t), ":latest") + "@" + requested

			got, layers, err := oci.Pull(t.Context(), t.TempDir(), ref, "arm64")
			if err != nil {
				t.Fatal(err)
			}

			if got.Ref != ref || got.Digest != digest(manifestBytes) || len(layers) != 3 {
				t.Fatalf("digest pull: %#v, layers %v", got, layers)
			}

			if got := r.tagReads.Load(); got != 0 {
				t.Fatalf("digest pull resolved a tag %d times", got)
			}
		})
	}
}

func TestPullRejectsManifestBodyTypeMismatch(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	r.manifest[mediaKey] = tarType
	r.tag(t, r.manifest, manifestType)

	_, _, err := oci.Pull(t.Context(), t.TempDir(), r.serve(t), "arm64")
	if err == nil {
		t.Fatal("manifest body type mismatch accepted")
	}
}

func TestPullRejectsExcessStreamPromptly(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	r.blocked = make(chan struct{})
	r.excess = true
	cache := t.TempDir()
	ref := r.serve(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)

	go func() { _, _, err := oci.Pull(ctx, cache, ref, "arm64"); done <- err }()

	select {
	case <-r.blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not start")
	}

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("excess stream accepted")
		}
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("pull waited for EOF after excess bytes")
	}

	wantNoTemporaryBlobs(t, cache)

	files, err := os.ReadDir(filepath.Join(cache, "blobs", "sha256"))
	if err != nil || len(files) != 0 {
		t.Fatalf("failed stream left files: %v, %v", files, err)
	}
}

func TestPullRejectsInvalidBlobDescriptor(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"negative_size", "algorithm", "overflow_size"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := fixture(t)
			layer := r.manifest["layers"].([]any)[0].(map[string]any)

			switch kind {
			case "negative_size":
				layer[sizeKey] = -1
			case "algorithm":
				layer[digestKey] = "sha512:" + strings.Repeat("a", 128)
			case "overflow_size":
				layer[sizeKey] = int64(1<<63 - 1)
			}

			r.tag(t, r.manifest, manifestType)

			_, _, err := oci.Pull(t.Context(), t.TempDir(), r.serve(t), "arm64")
			if err == nil || !strings.Contains(err.Error(), "invalid blob descriptor") {
				t.Fatalf("descriptor not rejected before fetch: %v", err)
			}

			if got := r.blobReads.Load(); got != 1 {
				t.Fatalf("got %d blob requests, want only the config request", got)
			}
		})
	}
}

func TestPullRejectsIndexBodyTypeMismatch(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	r.index[mediaKey] = tarType
	r.tag(t, r.index, indexType)

	_, _, err := oci.Pull(t.Context(), t.TempDir(), r.serve(t), "arm64")
	if err == nil {
		t.Fatal("index body type mismatch accepted")
	}
}

func TestPullRejectsNonSHA256DiffID(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	r.diffIDs[0] = "sha512:" + strings.Repeat("a", 128)
	r.config["rootfs"].(map[string]any)["diff_ids"] = r.diffIDs
	r.manifest[configKey] = r.add(t, r.config, configType, false)
	r.tag(t, r.manifest, manifestType)

	_, _, err := oci.Pull(t.Context(), t.TempDir(), r.serve(t), "arm64")
	if err == nil {
		t.Fatal("non-sha256 DiffID accepted")
	}
}
