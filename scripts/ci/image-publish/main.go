// Command image-publish uploads a verified OCI index or promotes it by digest.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	repo, err := name.NewRepository("ghcr.io/albertsko/sbxr-docker")
	if err != nil {
		return fmt.Errorf("repository: %w", err)
	}

	index, err := layout.ImageIndexFromPath("bin/source/layout")
	if err != nil {
		return fmt.Errorf("open verified index: %w", err)
	}

	auth := &authn.Basic{Username: os.Getenv("GITHUB_ACTOR"), Password: os.Getenv("GH_TOKEN")}
	if auth.Username == "" || auth.Password == "" {
		return errors.New("missing GHCR credentials")
	}

	return publish(repo, index, os.Getenv("EXPECTED_DIGEST"), os.Getenv("OPERATION"), remote.WithAuth(auth))
}

func publish(repo name.Repository, index v1.ImageIndex, expected, operation string, auth remote.Option) error {
	data, err := index.RawManifest()
	if err != nil {
		return fmt.Errorf("read index: %w", err)
	}

	hash, _, err := v1.SHA256(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("hash index: %w", err)
	}

	if hash.String() != expected {
		return fmt.Errorf("expected %s, got %s", expected, hash)
	}

	ref := repo.Digest(expected)

	switch operation {
	case "candidate":
		if err := remote.WriteIndex(ref, index, auth); err != nil {
			return fmt.Errorf("upload %s: %w", ref, err)
		}

		return verify(ref, data, auth)
	case "latest":
		if err := verify(ref, data, auth); err != nil {
			return err
		}

		tag := repo.Tag("latest")
		if err := remote.Put(tag, index, auth); err != nil {
			return fmt.Errorf("promote %s: %w", ref, err)
		}

		return verify(tag, data, auth)
	default:
		return errors.New("expected candidate or latest")
	}
}

func verify(ref name.Reference, data []byte, auth remote.Option) error {
	got, err := remote.Get(ref, auth)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", ref, err)
	}

	if got.MediaType != types.OCIImageIndex || !bytes.Equal(got.Manifest, data) {
		return fmt.Errorf("%s differs from the verified OCI index", ref)
	}

	fmt.Printf("Verified %s: %s\n", ref, got.Digest)

	return nil
}
