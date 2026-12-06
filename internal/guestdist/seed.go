package guestdist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// ValidRef reports whether an identity satisfies the supported guest contract.
func ValidRef(ref Ref) bool {
	return validRef(ref) && ref.Compatibility == Compatibility
}

// Cached verifies available bytes without fetching or changing selection.
func (s *Store) Cached(ctx context.Context, ref Ref) (Payload, error) {
	if !ValidRef(ref) {
		return Payload{}, errors.New("invalid or incompatible guest identity")
	}

	a, err := s.cached(ref)
	if err != nil {
		return Payload{}, fmt.Errorf("missing verified guest metadata: %w", err)
	}

	var paths [2]string
	for i, desc := range a.manifest.Layers {
		paths[i] = filepath.Join(s.Cache, "guest", "blobs", desc.Annotations[rawSHA][7:])
		if err := verifyFile(ctx, paths[i], desc); err != nil {
			return Payload{}, fmt.Errorf("missing or damaged guest payload: %w", err)
		}
	}

	return Payload{Kernel: paths[0], Root: paths[1]}, nil
}

// Seed imports a pinned local layout for offline verification harnesses, without selecting it.
func (s *Store) Seed(ctx context.Context, dir, digest string) (ref Ref, err error) {
	if !validHash(digest) {
		return Ref{}, errors.New("invalid index digest")
	}

	a, err := readLocalGuest(dir, digest)
	if err != nil {
		return Ref{}, err
	}

	lock, err := s.lock(ctx)
	if err != nil {
		return Ref{}, err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()

	for _, desc := range a.manifest.Layers {
		path := filepath.Join(s.Cache, "guest", "blobs", desc.Annotations[rawSHA][7:])
		if err := verifyFile(ctx, path, desc); err == nil {
			continue
		}

		stream, err := os.Open(filepath.Join(dir, "blobs", "sha256", desc.Digest.Hex))
		if err != nil {
			return Ref{}, fmt.Errorf("open local guest layer: %w", err)
		}

		if err := installBlob(ctx, path, stream, desc); err != nil {
			return Ref{}, err
		}
	}

	if err := s.saveMetadata(a); err != nil {
		return Ref{}, err
	}

	return a.ref, nil
}

func readLocalGuest(dir, digest string) (*artifact, error) {
	indexData, err := readSmall(filepath.Join(dir, "blobs", "sha256", digest[7:]))
	if err != nil {
		return nil, err
	}

	hash, err := v1.NewHash(digest)
	if err != nil {
		return nil, fmt.Errorf("parse index digest: %w", err)
	}

	var indexDesc v1.Descriptor

	indexDesc.Digest, indexDesc.Size = hash, int64(len(indexData))
	if err := verifyMetadata(indexData, indexDesc); err != nil {
		return nil, err
	}

	var index v1.IndexManifest
	if err := json.Unmarshal(indexData, &index); err != nil {
		return nil, fmt.Errorf("decode local index: %w", err)
	}

	child, err := selectChild(&index, runtime.GOARCH)
	if err != nil {
		return nil, err
	}

	childData, err := readSmall(filepath.Join(dir, "blobs", "sha256", child.Digest.Hex))
	if err != nil {
		return nil, err
	}

	if err := verifyMetadata(childData, child); err != nil {
		return nil, err
	}

	var manifest v1.Manifest
	if err := json.Unmarshal(childData, &manifest); err != nil {
		return nil, fmt.Errorf("decode local child: %w", err)
	}

	if err := validate(&index, &manifest, runtime.GOARCH); err != nil {
		return nil, err
	}

	configData, err := readSmall(filepath.Join(dir, "blobs", "sha256", manifest.Config.Digest.Hex))
	if err != nil {
		return nil, err
	}

	if err := verifyMetadata(configData, manifest.Config); err != nil {
		return nil, err
	}

	if err := validateConfig(configData, &manifest, runtime.GOARCH); err != nil {
		return nil, err
	}

	return &artifact{
		ref:   Ref{Version: index.Annotations[versionKey], Compatibility: Compatibility, Digest: digest},
		index: &index, manifest: &manifest, image: nil,
		indexData: indexData, childData: childData, configData: configData,
	}, nil
}
