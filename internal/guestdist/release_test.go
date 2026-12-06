package guestdist

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/registry"
)

func releaseFixture(t *testing.T, version string) Release {
	t.Helper()
	images, guest := fixtures(t, version)

	digest, err := Pack(t.Context(), version, images, guest)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}

	var sums strings.Builder

	for _, file := range []string{"packages/amd64.tsv", "packages/arm64.tsv", sourceNotices, "release-source"} {
		data := []byte(file)
		if err := os.WriteFile(filepath.Join(dir, file), data, 0o600); err != nil {
			t.Fatal(err)
		}

		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), file)
	}

	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	source := filepath.Join(t.TempDir(), "source-layout")

	sourceDigest, err := PackSource(t.Context(), version, dir, digest, source)
	if err != nil {
		t.Fatal(err)
	}

	hashes := make(map[string]string)

	for _, arch := range []string{sourceAMD64, sourceARM64} {
		for _, file := range []string{"kernel", "root.ext4"} {
			hashes["linux-"+arch+"/"+file] = fmt.Sprintf("%x", sha256.Sum256([]byte(version+":"+arch+":"+file)))
		}
	}

	return Release{
		Tag: version, GuestDigest: digest, SourceDigest: sourceDigest,
		GuestHashes: hashes, GuestLayout: guest, SourceLayout: source,
	}
}

func TestReleasePublication(t *testing.T) {
	t.Parallel()

	const (
		retry    = "retry"
		private  = "private-source"
		older    = "older"
		missing  = "missing-source"
		badHash  = "bad-hash"
		wrongTop = "wrong-top"
		resume   = "visibility-resume"
	)
	for _, scenario := range []string{"fresh", retry, private, "collision", older, missing, badHash, wrongTop, resume} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()

			handler := registry.New()

			var public atomic.Bool
			public.Store(scenario != resume)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if (scenario == private || !public.Load()) && r.Method == http.MethodGet &&
					strings.Contains(r.URL.Path, "/manifests/sha256:") {
					http.Error(w, "private", http.StatusForbidden)
					return
				}

				handler.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			c := client{
				repo:      strings.TrimPrefix(server.URL, "http://") + "/guest",
				transport: server.Client().Transport,
			}
			release := releaseFixture(t, "v1.2.3")

			switch scenario {
			case resume:
				if err := c.publishRelease(t.Context(), release, authn.NewMultiKeychain()); err == nil {
					t.Fatal("private source allowed publication")
				}

				if _, err := c.resolve(t.Context(), release.Tag, sourceAMD64); err == nil {
					t.Fatal("private source exposed guest")
				}

				public.Store(true)
			case retry:
				if err := c.publishRelease(t.Context(), release, authn.NewMultiKeychain()); err != nil {
					t.Fatal(err)
				}
			case "collision", older:
				newer := releaseFixture(t, "v1.2.4")

				tag := release.Tag
				if scenario == older {
					tag = "compat-1"
				}

				if err := c.push(t.Context(), newer.GuestLayout, tag, authn.NewMultiKeychain()); err != nil {
					t.Fatal(err)
				}
			case missing:
				release.SourceLayout = t.TempDir()
			case badHash:
				release.GuestHashes["linux-amd64/kernel"] = strings.Repeat("0", 64)
			case wrongTop:
				if err := os.WriteFile(
					filepath.Join(release.SourceLayout, "index.json"),
					[]byte(`{"schemaVersion":2,"manifests":[]}`),
					0o600,
				); err != nil {
					t.Fatal(err)
				}

				if err := VerifyRelease(t.Context(), release); err == nil {
					t.Fatal("accepted layout with an unbound publication root")
				}
			}

			err := c.publishRelease(t.Context(), release, authn.NewMultiKeychain())

			wantError := scenario != "fresh" && scenario != retry && scenario != resume
			if (err != nil) != wantError {
				t.Fatalf("publish error = %v, wantError %v", err, wantError)
			}

			if scenario == private || scenario == missing || scenario == badHash {
				if _, err := c.resolve(t.Context(), release.Tag, sourceAMD64); err == nil {
					t.Fatal("guest published before public source verification")
				}
			}
		})
	}
}
