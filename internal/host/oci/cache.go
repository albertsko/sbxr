package oci

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

const digestAlgorithm = "sha256"

func cacheBlob(cache string, ref name.Reference, desc v1.Descriptor, opts []remote.Option) error {
	dir := filepath.Join(cache, "blobs", digestAlgorithm)

	path := filepath.Join(dir, desc.Digest.Hex)
	if validCachedBlob(path, desc) {
		return nil
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create blob directory: %w", err)
	}

	layer, err := remote.Layer(ref.Context().Digest(desc.Digest.String()), opts...)
	if err != nil {
		return fmt.Errorf("fetch blob: %w", err)
	}

	stream, err := layer.Compressed()
	if err != nil {
		return fmt.Errorf("open blob: %w", err)
	}
	defer func() { _ = stream.Close() }()

	file, err := os.CreateTemp(dir, ".pull-")
	if err != nil {
		return fmt.Errorf("create temporary blob: %w", err)
	}
	defer func() { _ = os.Remove(file.Name()) }()
	defer func() { _ = file.Close() }()

	hash := sha256.New()

	size, err := io.Copy(io.MultiWriter(file, hash), stream)
	if err != nil {
		return fmt.Errorf("copy blob: %w", err)
	}

	if size != desc.Size || desc.Digest.Algorithm != digestAlgorithm ||
		fmt.Sprintf("%x", hash.Sum(nil)) != desc.Digest.Hex {
		return fmt.Errorf("descriptor mismatch for %s", desc.Digest)
	}

	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync blob: %w", err)
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("close blob: %w", err)
	}

	if err := os.Rename(file.Name(), filepath.Join(dir, desc.Digest.Hex)); err != nil {
		return fmt.Errorf("publish blob: %w", err)
	}

	return nil
}

func validCachedBlob(path string, desc v1.Descriptor) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != desc.Size {
		return false
	}

	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()

	hash := sha256.New()
	size, err := io.Copy(hash, file)

	return err == nil && size == desc.Size && desc.Digest.Algorithm == digestAlgorithm &&
		fmt.Sprintf("%x", hash.Sum(nil)) == desc.Digest.Hex
}

func verifyBytes(data []byte, desc v1.Descriptor) error {
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	if desc.Digest.Algorithm != digestAlgorithm || desc.Digest.Hex != sum || desc.Size != int64(len(data)) {
		return fmt.Errorf("descriptor mismatch for %s", desc.Digest)
	}

	return nil
}
