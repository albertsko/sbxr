package registry

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

const pingPath = "/v2/"

type anonymous struct{}

func (anonymous) Resolve(authn.Resource) (authn.Authenticator, error) {
	return authn.Anonymous, nil
}

func digest(s string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(s)))
}

func TestOpen(t *testing.T) {
	t.Parallel()

	const layer = "layer content"

	config := fmt.Sprintf(`{"os":"linux","architecture":%q,"config":{"User":"guest"},"rootfs":{"type":"layers","diff_ids":[%q]}}`, runtime.GOARCH, digest(layer))

	for _, tc := range []struct {
		name, fault             string
		manifest, config, layer types.MediaType
	}{
		{"native", "", types.OCIManifestSchema1, types.OCIConfigJSON, types.OCIUncompressedLayer},
		{"Docker", "", types.DockerManifestSchema2, types.DockerConfigJSON, types.DockerUncompressedLayer},
		{"missing child", "child", types.OCIManifestSchema1, types.OCIConfigJSON, types.OCIUncompressedLayer},
		{"missing layer", "layer", types.OCIManifestSchema1, types.OCIConfigJSON, types.OCIUncompressedLayer},
		{"corrupt layer", "corrupt", types.OCIManifestSchema1, types.OCIConfigJSON, types.OCIUncompressedLayer},
		{"wrong manifest digest", "digest", types.OCIManifestSchema1, types.OCIConfigJSON, types.OCIUncompressedLayer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			manifest := fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[{"mediaType":%q,"digest":%q,"size":%d}]}`,
				tc.manifest, tc.config, digest(config), len(config), tc.layer, digest(layer), len(layer))
			index := fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"platform":{"os":"windows"}},{"mediaType":%q,"digest":%q,"size":%d,"platform":{"os":"linux","architecture":%q}}]}`,
				tc.manifest, digest(manifest), len(manifest), runtime.GOARCH)

			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case pingPath:
					return
				case "/v2/test/manifests/latest":
					w.Header().Set("Content-Type", string(types.OCIImageIndex))
					_, _ = w.Write([]byte(index))
				case "/v2/test/manifests/" + digest(manifest):
					if tc.fault == "child" {
						http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)

						return
					}

					w.Header().Set("Content-Type", string(tc.manifest))

					if tc.fault == "digest" {
						_, _ = w.Write([]byte(" "))
					}

					_, _ = w.Write([]byte(manifest))
				case "/v2/test/blobs/" + digest(config):
					_, _ = w.Write([]byte(config))
				case "/v2/test/blobs/" + digest(layer):
					switch tc.fault {
					case "layer":
						http.Error(w, `{"errors":[{"code":"BLOB_UNKNOWN"}]}`, http.StatusNotFound)
					case "corrupt":
						_, _ = w.Write([]byte("bad!! content"))
					default:
						_, _ = w.Write([]byte(layer))
					}
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			ref := strings.TrimPrefix(server.URL, "https://") + "/test"

			a, err := open(t.Context(), ref, 1<<20, server.Client().Transport, anonymous{})
			if err != nil {
				if tc.fault == "" || errors.Is(err, ErrMissing) {
					t.Fatal(err)
				}

				return
			}

			if err := a.Close(); err != nil {
				t.Fatal(err)
			}

			if tc.fault != "" || a.Digest != digest(manifest) || a.Process.User != "guest" {
				t.Fatalf("unexpected image: %+v", a)
			}
		})
	}
}

func TestMissing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		code    string
		status  int
		missing bool
	}{
		{"MANIFEST_UNKNOWN", http.StatusNotFound, true},
		{"NAME_UNKNOWN", http.StatusNotFound, true},
		{"DENIED", http.StatusNotFound, false},
		{"UNAUTHORIZED", http.StatusUnauthorized, false},
		{"MANIFEST_UNKNOWN", http.StatusForbidden, false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == pingPath {
					return
				}

				http.Error(w, fmt.Sprintf(`{"errors":[{"code":%q}]}`, tc.code), tc.status)
			}))
			defer server.Close()

			ref := strings.TrimPrefix(server.URL, "https://") + "/test"

			_, err := open(t.Context(), ref, 1<<20, server.Client().Transport, anonymous{})
			if err == nil || errors.Is(err, ErrMissing) != tc.missing {
				t.Fatalf("expected missing=%v, got %v", tc.missing, err)
			}
		})
	}
}

func TestRejectHTTPRedirect(t *testing.T) {
	t.Parallel()

	plain := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("followed a registry redirect over plaintext HTTP")
	}))
	defer plain.Close()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pingPath {
			return
		}

		http.Redirect(w, r, plain.URL, http.StatusFound)
	}))
	defer server.Close()

	ref := strings.TrimPrefix(server.URL, "https://") + "/test"

	_, err := open(t.Context(), ref, 1<<20, server.Client().Transport, anonymous{})
	if err == nil || errors.Is(err, ErrMissing) {
		t.Fatalf("expected HTTPS failure, got %v", err)
	}
}
