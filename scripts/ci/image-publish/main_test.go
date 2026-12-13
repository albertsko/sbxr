package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestPublish(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(registry.New())
	defer server.Close()

	repo, err := name.NewRepository(strings.TrimPrefix(server.URL, "http://")+"/test/image", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}

	images, err := random.Index(128, 1, 2)
	if err != nil {
		t.Fatal(err)
	}

	path, err := layout.Write(t.TempDir(), mutate.IndexMediaType(images, types.OCIImageIndex))
	if err != nil {
		t.Fatal(err)
	}

	index, err := path.ImageIndex()
	if err != nil {
		t.Fatal(err)
	}

	digest, err := index.Digest()
	if err != nil {
		t.Fatal(err)
	}

	auth := remote.WithAuth(authn.Anonymous)
	if err := publish(repo, index, "sha256:"+strings.Repeat("0", 64), "candidate", auth); err == nil {
		t.Fatal("accepted a different digest")
	}

	if err := publish(repo, index, digest.String(), "latest", auth); err == nil {
		t.Fatal("promoted an absent candidate")
	}

	if err := publish(repo, index, digest.String(), "candidate", auth); err != nil {
		t.Fatal(err)
	}

	tags, err := remote.List(repo, auth)
	if err != nil || len(tags) != 0 {
		t.Fatalf("candidate tags: %v, error: %v", tags, err)
	}

	if err := publish(repo, index, digest.String(), "latest", auth); err != nil {
		t.Fatal(err)
	}

	got, err := remote.Get(repo.Tag("latest"), auth)
	if err != nil {
		t.Fatal(err)
	}

	if got.Digest != digest {
		t.Fatalf("latest: got %s, want %s", got.Digest, digest)
	}
}
