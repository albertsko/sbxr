package guestdist

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"golang.org/x/sys/unix"
)

func TestSourceRejectsMetadataFIFO(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"SHA256SUMS", sourceNotices} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			for _, metadata := range []string{"SHA256SUMS", sourceNotices} {
				if metadata == name {
					if err := unix.Mkfifo(filepath.Join(dir, metadata), 0o600); err != nil {
						t.Fatal(err)
					}

					continue
				}

				if err := os.WriteFile(filepath.Join(dir, metadata), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			_, err := PackSource(t.Context(), "v1.2.3", dir,
				"sha256:"+strings.Repeat("a", 64), filepath.Join(t.TempDir(), "layout"))
			if err == nil || !strings.Contains(err.Error(), "special source file: "+name) {
				t.Fatalf("PackSource() error = %v, want special source file rejection", err)
			}
		})
	}
}

func TestSourcePushRoundTrip(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}

	var sums strings.Builder

	for _, file := range []string{"packages/amd64.tsv", "packages/arm64.tsv", testNotices, "source"} {
		data := []byte(file)
		if err := os.WriteFile(filepath.Join(dir, file), data, 0o600); err != nil {
			t.Fatal(err)
		}

		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), file)
	}

	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(filepath.Join(dir, "source"), 0o755); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "layout")
	guest := "sha256:" + strings.Repeat("a", 64)

	digest, err := PackSource(t.Context(), "v1.2.3", dir, guest, out)
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(registry.New())
	t.Cleanup(server.Close)

	client := client{repo: strings.TrimPrefix(server.URL, "http://") + "/source", transport: server.Client().Transport}
	if err := client.push(t.Context(), out, "v1.2.3-source", authn.NewMultiKeychain()); err != nil {
		t.Fatal(err)
	}

	ref, err := name.ParseReference(client.repo + "@" + digest)
	if err != nil {
		t.Fatal(err)
	}

	image, err := remote.Image(ref, remote.WithContext(t.Context()))
	if err != nil {
		t.Fatal(err)
	}

	got, err := image.Digest()
	if err != nil || got.String() != digest {
		t.Fatalf("digest: %s %v", got, err)
	}

	layers, err := image.Layers()
	if err != nil {
		t.Fatal(err)
	}

	for i, arch := range []string{testAMD64, testARM64} {
		reader, err := layers[i].Compressed()
		if err != nil {
			t.Fatal(err)
		}

		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}

		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}

		if string(data) != "packages/"+arch+".tsv" {
			t.Fatalf("packages: %q", data)
		}

		verified, err := SourcePackages(t.Context(), image, guest, arch)
		if err != nil || string(verified) != string(data) {
			t.Fatalf("verified packages: %q %v", verified, err)
		}
	}

	if _, err := SourcePackages(t.Context(), image, "sha256:"+strings.Repeat("b", 64), testAMD64); err == nil {
		t.Fatal("accepted unrelated guest binding")
	}

	reader, err := layers[2].Compressed()
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = reader.Close() }()

	zipped, err := gzip.NewReader(reader)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = zipped.Close() }()

	archive := tar.NewReader(zipped)
	found := 0

	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		if header.Name == "source" && header.Mode != 0o755 {
			t.Fatalf("lost source executable mode: %o", header.Mode)
		}

		data, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}

		want, err := os.ReadFile(filepath.Join(dir, header.Name))
		if err != nil {
			t.Fatal(err)
		}

		if string(data) != string(want) {
			t.Fatalf("source mismatch: %s", header.Name)
		}

		found++
	}

	if found != 5 {
		t.Fatalf("source entries: %d", found)
	}
}
