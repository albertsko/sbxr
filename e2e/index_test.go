package e2e

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

const guestOS = "linux"

func rehearsalIndex(t *testing.T, path string, native v1.Descriptor) *io.SectionReader {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var index v1.IndexManifest
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}

	if index.SchemaVersion != 2 || index.MediaType != types.OCIImageIndex || len(index.Manifests) != 2 {
		t.Fatal("expected a two-platform OCI index")
	}

	children := make(map[string]v1.Descriptor)

	for _, child := range index.Manifests {
		if child.Platform == nil || child.Platform.OS != guestOS || child.MediaType != types.OCIManifestSchema1 ||
			child.Size <= 0 || child.Digest.Algorithm != "sha256" {
			t.Fatalf("invalid index child: %+v", child)
		}

		children[child.Platform.Architecture] = child
	}

	if children["arm64"].Size == 0 || children["amd64"].Size == 0 || children["arm64"].Digest == children["amd64"].Digest {
		t.Fatal("expected distinct arm64 and amd64 manifests")
	}

	child := children[runtime.GOARCH]
	if child.Digest != native.Digest || child.Size != native.Size || child.MediaType != native.MediaType ||
		native.Platform == nil || !native.Platform.Equals(*child.Platform) {
		t.Fatalf("index child for linux/%s does not match archive %s", runtime.GOARCH, native.Digest)
	}

	t.Logf("serving index sha256:%x, native child %s", sha256.Sum256(data), child.Digest)

	return io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data)))
}

func TestRehearsalRegistry(t *testing.T) {
	t.Parallel()

	descriptor := func(arch string) v1.Descriptor {
		return v1.Descriptor{
			MediaType: types.OCIManifestSchema1,
			Digest:    v1.Hash{Algorithm: "sha256", Hex: fmt.Sprintf("%x", sha256.Sum256([]byte(arch)))},
			Size:      int64(len(arch)),
			Platform:  &v1.Platform{OS: guestOS, Architecture: arch},
		}
	}

	native, other := descriptor("arm64"), descriptor("amd64")
	if runtime.GOARCH == "amd64" {
		native, other = other, native
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "native.tar")

	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}

	single, err := json.Marshal(v1.IndexManifest{SchemaVersion: 2, Manifests: []v1.Descriptor{native}})
	if err != nil {
		t.Fatal(err)
	}

	layout := tar.NewWriter(file)
	write(t, layout, "index.json", single)
	write(t, layout, "blobs/sha256/"+native.Digest.Hex, []byte(runtime.GOARCH))

	if err := layout.Close(); err != nil {
		t.Fatal(err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	index := v1.IndexManifest{SchemaVersion: 2, MediaType: types.OCIImageIndex, Manifests: []v1.Descriptor{other, native}}

	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	indexPath := filepath.Join(dir, "index.json")
	if err := os.WriteFile(indexPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	server, digest := serveImage(t, path, indexPath)
	defer server.Close()

	if digest != native.Digest.String() {
		t.Fatalf("registry expected %s, want %s", digest, native.Digest)
	}

	check := func(ref string, status int, want []byte) {
		t.Helper()

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/v2/albertsko/sbxr-docker/manifests/"+ref, nil)
		if err != nil {
			t.Fatal(err)
		}

		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()

		got, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status || (want != nil && !bytes.Equal(got, want)) {
			t.Fatalf("%s: %s %q, %v", ref, resp.Status, got, err)
		}
	}

	check("latest", http.StatusOK, data)
	check(digest, http.StatusOK, []byte(runtime.GOARCH))
	check(other.Digest.String(), http.StatusNotFound, nil)
}
