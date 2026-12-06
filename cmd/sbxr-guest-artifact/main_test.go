package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

const (
	testAMD64 = "amd64"
	testARM64 = "arm64"
)

func TestCommandRejectsInvalidArguments(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{nil, {"wat"}, {"pack"}, {"push"}} {
		if err := run(t.Context(), args, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestPackSource(t *testing.T) {
	t.Parallel()

	for _, mutation := range []string{"", "missing", "hash", "symlink", "no-notices"} {
		t.Run(mutation, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "packages"), 0o700); err != nil {
				t.Fatal(err)
			}

			var sums strings.Builder

			for _, name := range []string{
				"packages/amd64.tsv", "packages/arm64.tsv", "THIRD-PARTY.md", "source.tar.xz",
			} {
				data := []byte(name)
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}

				fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
			}

			if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
				t.Fatal(err)
			}

			switch mutation {
			case "no-notices":
				if err := os.Remove(filepath.Join(dir, "THIRD-PARTY.md")); err != nil {
					t.Fatal(err)
				}

				var filtered strings.Builder

				for line := range strings.SplitSeq(sums.String(), "\n") {
					if line != "" && !strings.HasSuffix(line, "  THIRD-PARTY.md") {
						fmt.Fprintln(&filtered, line)
					}
				}

				if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(filtered.String()), 0o600); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(filepath.Join(dir, "source.tar.xz")); err != nil {
					t.Fatal(err)
				}
			case "hash":
				if err := os.WriteFile(filepath.Join(dir, "source.tar.xz"), []byte("wrong"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink("/etc/passwd", filepath.Join(dir, "escape")); err != nil {
					t.Fatal(err)
				}
			}

			dest := filepath.Join(t.TempDir(), "source")

			var stdout bytes.Buffer

			binding := "sha256:" + strings.Repeat("a", 64)

			err := run(t.Context(), []string{
				"pack-source", "--version", "v1.2.3", "--dir", dir,
				"--guest-digest", binding, "--out", dest,
			}, &stdout)
			if mutation != "" {
				if err == nil {
					t.Fatal("accepted invalid source tree")
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			lp, err := layout.FromPath(dest)
			if err != nil {
				t.Fatal(err)
			}

			index, err := lp.ImageIndex()
			if err != nil {
				t.Fatal(err)
			}

			top, err := index.IndexManifest()
			if err != nil {
				t.Fatal(err)
			}

			image, err := lp.Image(top.Manifests[0].Digest)
			if err != nil {
				t.Fatal(err)
			}

			manifest, err := image.Manifest()
			if err != nil {
				t.Fatal(err)
			}

			if stdout.String() != top.Manifests[0].Digest.String()+"\n" ||
				manifest.Annotations["io.sbxr.guest.digest"] != binding || len(manifest.Layers) != 3 {
				t.Fatalf("invalid source manifest: %+v", manifest)
			}

			registryHandler := registry.New()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, manifest.Layers[2].Digest.String()) {
					t.Error("packages fetched full source archive")
					http.Error(w, "source archive forbidden", http.StatusForbidden)

					return
				}

				registryHandler.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)

			ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://") + "/sources:test")
			if err != nil {
				t.Fatal(err)
			}

			if err := remote.Write(ref, image, remote.WithContext(t.Context())); err != nil {
				t.Fatal(err)
			}

			for _, arch := range []string{testAMD64, testARM64} {
				var output bytes.Buffer

				args := []string{
					"packages", "--ref", ref.Context().Name() + "@" + top.Manifests[0].Digest.String(),
					"--guest-digest", binding, "--arch", arch,
				}
				if err := run(t.Context(), args, &output); err != nil {
					t.Fatal(err)
				}

				if output.String() != "packages/"+arch+".tsv" {
					t.Fatalf("wrong packages: %q", output.String())
				}

				args[4] = "sha256:" + strings.Repeat("b", 64)
				if err := run(t.Context(), args, &output); err == nil {
					t.Fatal("accepted wrong binding")
				}
			}

			for i, arch := range []string{testAMD64, testARM64} {
				desc := manifest.Layers[i]

				data, err := os.ReadFile(filepath.Join(dest, "blobs", "sha256", desc.Digest.Hex))
				if err != nil {
					t.Fatal(err)
				}

				if string(data) != "packages/"+arch+".tsv" || desc.Annotations["io.sbxr.arch"] != arch ||
					string(desc.MediaType) != "application/vnd.sbxr.packages.v1+tsv" {
					t.Fatalf("wrong manifest layer: %+v %q", desc, data)
				}
			}
		})
	}
}

func TestPackPrintsGuestIndexDigest(t *testing.T) {
	t.Parallel()

	images := t.TempDir()
	for _, arch := range []string{testAMD64, testARM64} {
		dir := filepath.Join(images, "linux-"+arch)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		var sums strings.Builder

		for _, name := range []string{"kernel", "root.ext4", "THIRD-PARTY.md"} {
			data := []byte(arch + name)
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}

			fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
		}

		if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	dest := filepath.Join(t.TempDir(), "layout")

	var stdout bytes.Buffer
	if err := run(t.Context(), []string{
		"pack", "--version", "v1.2.3", "--images", images, "--out", dest,
	}, &stdout); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dest, "index.json"))
	if err != nil {
		t.Fatal(err)
	}

	var index struct {
		Manifests []struct{ Digest string }
	}
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}

	if len(index.Manifests) != 1 || stdout.String() != index.Manifests[0].Digest+"\n" {
		t.Fatalf("stdout is not guest index: %q", stdout.String())
	}

	if strings.TrimSpace(stdout.String()) == fmt.Sprintf("sha256:%x", sha256.Sum256(data)) {
		t.Fatal("stdout is the layout index digest")
	}
}
