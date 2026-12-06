package guestdist

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

const (
	kernelFile = "kernel"
	rootFile   = "root.ext4"
)

func localManifests(t *testing.T, dir, digest string) (*v1.IndexManifest, *v1.Manifest) {
	t.Helper()

	read := func(digest string, into any) {
		t.Helper()

		data, err := os.ReadFile(filepath.Join(dir, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:")))
		if err != nil {
			t.Fatal(err)
		}

		if err := json.Unmarshal(data, into); err != nil {
			t.Fatal(err)
		}
	}

	var index v1.IndexManifest
	read(digest, &index)

	var manifest v1.Manifest
	read(index.Manifests[0].Digest.String(), &manifest)

	return &index, &manifest
}

func fixtures(t *testing.T, version string) (string, string) {
	t.Helper()

	images := t.TempDir()
	for _, arch := range []string{"amd64", "arm64"} {
		dir := filepath.Join(images, "linux-"+arch)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		var sums strings.Builder

		for _, name := range []string{kernelFile, rootFile, "THIRD-PARTY.md"} {
			data := []byte(version + ":" + arch + ":" + name)
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}

			fmt.Fprintf(&sums, "%x  ./%s\n", sha256.Sum256(data), name)
		}

		if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return images, filepath.Join(t.TempDir(), "layout")
}

func TestArtifactRoundTrip(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(registry.New())
	t.Cleanup(server.Close)
	client := client{repo: strings.TrimPrefix(server.URL, "http://") + "/guest", transport: server.Client().Transport}
	images, out := fixtures(t, "v1.2.3")

	digest, err := Pack(t.Context(), "v1.2.3", images, out)
	if err != nil {
		t.Fatal(err)
	}

	if err := client.push(t.Context(), out, "compat-1", authn.NewMultiKeychain()); err != nil {
		t.Fatal(err)
	}

	ref, err := client.resolve(t.Context(), "compat-1", runtime.GOARCH)
	if err != nil || ref != (Ref{Version: "v1.2.3", Compatibility: 1, Digest: digest}) {
		t.Fatalf("resolve: %+v, %v", ref, err)
	}
	// A moving tag cannot change the bytes behind the already resolved reference.
	newImages, newOut := fixtures(t, "v1.2.4")
	if _, err := Pack(t.Context(), "v1.2.4", newImages, newOut); err != nil {
		t.Fatal(err)
	}

	if err := client.push(t.Context(), newOut, "compat-1", authn.NewMultiKeychain()); err != nil {
		t.Fatal(err)
	}

	for _, arch := range []string{"amd64", "arm64"} {
		artifact, err := client.read(t.Context(), ref.Digest, arch)
		if err != nil {
			t.Fatal(err)
		}

		for i, name := range []string{kernelFile, rootFile} {
			layer, err := artifact.image.LayerByDigest(artifact.manifest.Layers[i].Digest)
			if err != nil {
				t.Fatal(err)
			}

			stream, err := layer.Compressed()
			if err != nil {
				t.Fatal(err)
			}

			var reader io.Reader = stream
			if i == 1 {
				z, err := gzip.NewReader(stream)
				if err != nil {
					t.Fatal(err)
				}

				t.Cleanup(func() { _ = z.Close() })

				reader = z
			}

			data, err := io.ReadAll(reader)
			if closeErr := stream.Close(); err != nil || closeErr != nil {
				t.Fatalf("read: %v, close: %v", err, closeErr)
			}

			if string(data) != "v1.2.3:"+arch+":"+name {
				t.Fatalf("wrong pinned %s: %q", name, data)
			}
		}
	}
}

func TestArtifactRejectsInvalidManifest(t *testing.T) {
	t.Parallel()

	cases := map[string]func(*v1.IndexManifest, *v1.Manifest){
		"missing arch": func(i *v1.IndexManifest, _ *v1.Manifest) { i.Manifests = i.Manifests[:1] },
		"duplicate arch": func(i *v1.IndexManifest, _ *v1.Manifest) {
			i.Manifests[1].Platform = i.Manifests[0].Platform
		},
		"wrong os":       func(i *v1.IndexManifest, _ *v1.Manifest) { i.Manifests[0].Platform.OS = "darwin" },
		"missing role":   func(_ *v1.IndexManifest, m *v1.Manifest) { m.Layers = m.Layers[:1] },
		"duplicate role": func(_ *v1.IndexManifest, m *v1.Manifest) { m.Layers[1] = m.Layers[0] },
		"size":           func(_ *v1.IndexManifest, m *v1.Manifest) { m.Layers[0].Size = 0 },
		"hash":           func(_ *v1.IndexManifest, m *v1.Manifest) { m.Layers[0].Digest.Hex = "bad" },
		"raw hash": func(_ *v1.IndexManifest, m *v1.Manifest) {
			m.Layers[0].Annotations[rawSHA] = "sha256:BAD"
		},
		"raw size":            func(_ *v1.IndexManifest, m *v1.Manifest) { m.Layers[0].Annotations[rawSize] = "-1" },
		"annotation mismatch": func(_ *v1.IndexManifest, m *v1.Manifest) { m.Annotations[versionKey] = "v2.0.0" },
		"external URL": func(_ *v1.IndexManifest, m *v1.Manifest) {
			m.Layers[0].URLs = []string{"https://example.com/blob"}
		},
		"index URL": func(i *v1.IndexManifest, _ *v1.Manifest) {
			i.Manifests[0].URLs = []string{"https://example.com/blob"}
		},
		"unsupported media": func(_ *v1.IndexManifest, m *v1.Manifest) { m.Layers[0].MediaType = "application/tar" },
		"compat integer":    func(i *v1.IndexManifest, _ *v1.Manifest) { i.Annotations[compatKey] = "01" },
		"semver":            func(i *v1.IndexManifest, _ *v1.Manifest) { i.Annotations[versionKey] = "1.2.3" },
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			images, out := fixtures(t, "v1.2.3")

			digest, err := Pack(t.Context(), "v1.2.3", images, out)
			if err != nil {
				t.Fatal(err)
			}

			index, manifest := localManifests(t, out, digest)
			damage(index, manifest)

			if err := validate(index, manifest, "amd64"); err == nil {
				t.Fatal("accepted invalid artifact")
			}
			// Publish the damaged document under its real digest, rather than only
			// checking the validator in isolation from the registry reader.
			child, err := writeJSON(out, manifest, index.Manifests[0].MediaType)
			if err != nil {
				t.Fatal(err)
			}

			index.Manifests[0].Digest, index.Manifests[0].Size = child.Digest, child.Size

			guest, err := writeJSON(out, index, index.MediaType)
			if err != nil {
				t.Fatal(err)
			}

			var top v1.IndexManifest

			top.SchemaVersion, top.MediaType = 2, index.MediaType
			top.Manifests = []v1.Descriptor{guest}

			data, err := json.Marshal(top)
			if err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(filepath.Join(out, "index.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}

			server := httptest.NewServer(registry.New())
			t.Cleanup(server.Close)

			c := client{
				repo:      strings.TrimPrefix(server.URL, "http://") + "/guest",
				transport: server.Client().Transport,
			}
			if err := c.push(t.Context(), out, UpgradeTag, authn.NewMultiKeychain()); err != nil {
				// Invalid blob references can also be rejected by the publisher.
				t.Logf("publisher rejected invalid artifact: %v", err)
				return
			}

			if _, err := c.resolve(t.Context(), UpgradeTag, "amd64"); err == nil {
				t.Fatal("registry reader accepted invalid artifact")
			}
		})
	}
}

func TestPackChecksumsAndDestination(t *testing.T) {
	t.Parallel()

	images, out := fixtures(t, "v1.2.3")
	if err := os.WriteFile(filepath.Join(images, "linux-arm64", rootFile), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Pack(t.Context(), "v1.2.3", images, out); err == nil {
		t.Fatal("accepted wrong raw checksum")
	}

	validImages, freshOut := fixtures(t, "v1.2.3")
	if _, err := Pack(t.Context(), "v1.2", validImages, freshOut); err == nil {
		t.Fatal("accepted partial version")
	}

	if _, err := Resolve(t.Context(), "docker.io/other/guest", "compat-1", "arm64"); err == nil {
		t.Fatal("accepted nonproduction repository")
	}
}

type countingManifestTransport struct {
	base      http.RoundTripper
	bytesRead atomic.Int64
	chunked   atomic.Bool
}

func (c *countingManifestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := c.base.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("test transport: %w", err)
	}

	if response.StatusCode == http.StatusOK && req.URL.Path != "/v2/" {
		c.chunked.Store(len(response.TransferEncoding) == 1 && response.TransferEncoding[0] == "chunked")
		response.Body = &countingManifestBody{ReadCloser: response.Body, count: &c.bytesRead}
	}

	return response, nil
}

type countingManifestBody struct {
	io.ReadCloser
	count *atomic.Int64
}

func (c *countingManifestBody) Read(data []byte) (int, error) {
	n, err := c.ReadCloser.Read(data)
	c.count.Add(int64(n))

	return n, err //nolint:wrapcheck // Preserve the reader EOF contract.
}

func TestArtifactBoundsManifestReads(t *testing.T) {
	t.Parallel()

	for _, redirected := range []bool{false, true} {
		t.Run(fmt.Sprint(redirected), func(t *testing.T) {
			t.Parallel()
			testManifestReadLimit(t, redirected)
		})
	}
}

func testManifestReadLimit(t *testing.T, redirected bool) {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusOK)
			return
		}

		if redirected && strings.Contains(r.URL.Path, "/manifests/") {
			http.Redirect(w, r, "/objects/first", http.StatusTemporaryRedirect)
			return
		}

		if r.URL.Path == "/objects/first" {
			http.Redirect(w, r, "/objects/final", http.StatusTemporaryRedirect)
			return
		}

		w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")

		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush response: %v", err)
			return
		}
		// Flushing before the body makes this a real chunked response.
		_, _ = io.WriteString(w, strings.Repeat(" ", 2*maxMetadata))
	}))
	t.Cleanup(server.Close)
	transport := &countingManifestTransport{base: server.Client().Transport}

	c := client{repo: strings.TrimPrefix(server.URL, "http://") + "/guest", transport: transport}
	if _, err := c.resolve(t.Context(), UpgradeTag, "arm64"); err == nil {
		t.Fatal("accepted oversized manifest")
	}

	if !transport.chunked.Load() {
		t.Fatal("test response was not chunked")
	}

	if got := transport.bytesRead.Load(); got != maxMetadata+1 {
		t.Fatalf("read %d manifest bytes, want %d", got, maxMetadata+1)
	}
}

func TestArtifactDoesNotLimitBlobReads(t *testing.T) {
	t.Parallel()

	body := strings.Repeat("x", 2*maxMetadata)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	client := server.Client()
	client.Transport = manifestTransport{base: client.Transport}
	path := "/v2/team/manifests/guest/blobs/sha256:" + strings.Repeat("a", 64)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}

	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	data, readErr := io.ReadAll(response.Body)
	if closeErr := response.Body.Close(); readErr != nil || closeErr != nil {
		t.Fatalf("read: %v, close: %v", readErr, closeErr)
	}

	if string(data) != body {
		t.Fatalf("blob was truncated to %d bytes", len(data))
	}
}

func TestArtifactReferenceCannotEscapeRepository(t *testing.T) {
	t.Parallel()

	c := client{repo: Repository, transport: nil}
	for _, value := range []string{
		"", "compat-1@sha256:" + strings.Repeat("a", 64),
		"sha256:" + strings.Repeat("A", 64), "compat-1/other", "https://example.com/image",
	} {
		if _, err := c.reference(value); err == nil {
			t.Errorf("accepted reference %q", value)
		}
	}
}

func TestPackExistingDestination(t *testing.T) {
	t.Parallel()
	images, out := fixtures(t, "v1.2.3")

	digest, err := Pack(t.Context(), "v1.2.3", images, out)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Pack(t.Context(), "v1.2.4", images, out); err == nil {
		t.Fatal("overwrote existing layout")
	}

	index, _ := localManifests(t, out, digest)
	if index.Annotations[versionKey] != "v1.2.3" {
		t.Fatal("changed original layout")
	}
}

func TestPackRejectsUnusableNotices(t *testing.T) {
	t.Parallel()

	for _, notices := range []string{"", strings.Repeat("\x00", maxMetadata/2)} {
		t.Run(fmt.Sprint(len(notices)), func(t *testing.T) {
			t.Parallel()
			images, out := fixtures(t, "v1.2.3")

			dir := filepath.Join(images, "linux-amd64")
			if err := os.WriteFile(filepath.Join(dir, "THIRD-PARTY.md"), []byte(notices), 0o600); err != nil {
				t.Fatal(err)
			}

			var sums strings.Builder

			for _, name := range []string{kernelFile, rootFile, "THIRD-PARTY.md"} {
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}

				fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
			}

			if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
				t.Fatal(err)
			}

			if _, err := Pack(t.Context(), "v1.2.3", images, out); err == nil {
				t.Fatal("packed notices that readers cannot accept")
			}
		})
	}
}
