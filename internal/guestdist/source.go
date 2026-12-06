package guestdist

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

const packagesType types.MediaType = "application/vnd.sbxr.packages.v1+tsv"

const (
	sourceGuestKey      = "io.sbxr.guest.digest"
	sourceArchKey       = "io.sbxr.arch"
	sourceAMD64         = "amd64"
	sourceARM64         = "arm64"
	sourceHashAlgorithm = "sha256"
	sourceNotices       = "THIRD-PARTY.md"
	sourceChecksums     = "SHA256SUMS"
)

// SourcePackages reads only the selected small manifest from a source image.
func SourcePackages(ctx context.Context, image v1.Image, guestDigest, arch string) ([]byte, error) {
	manifest, err := image.Manifest()
	if err != nil {
		return nil, fmt.Errorf("source manifest: %w", err)
	}

	if !validHash(guestDigest) || manifest.Annotations[sourceGuestKey] != guestDigest ||
		!validVersion(manifest.Annotations[versionKey]) || len(manifest.Layers) != 3 ||
		(arch != sourceAMD64 && arch != sourceARM64) {
		return nil, errors.New("invalid source guest binding or manifest")
	}

	index := 0
	if arch == sourceARM64 {
		index = 1
	}

	desc := manifest.Layers[index]
	if desc.MediaType != packagesType || desc.Annotations[sourceArchKey] != arch ||
		desc.Size <= 0 || desc.Size > maxMetadata {
		return nil, errors.New("invalid source packages descriptor")
	}

	layer, err := image.LayerByDigest(desc.Digest)
	if err != nil {
		return nil, fmt.Errorf("source packages layer: %w", err)
	}

	reader, err := layer.Compressed()
	if err != nil {
		return nil, fmt.Errorf("open source packages: %w", err)
	}

	data, readErr := io.ReadAll(io.LimitReader(contextReader{ctx: ctx, reader: reader}, maxMetadata+1))
	if err := errors.Join(readErr, reader.Close()); err != nil {
		return nil, fmt.Errorf("read source packages: %w", err)
	}

	if int64(len(data)) != desc.Size || fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != desc.Digest.String() {
		return nil, errors.New("source packages digest mismatch")
	}

	return data, nil
}

// PackSource packs a verified corresponding-source tree, bound to one guest index.
// The caller compares merged package manifests with the native image outputs.
func PackSource(ctx context.Context, version, dir, guestDigest, out string) (string, error) {
	if !validVersion(version) || !validHash(guestDigest) {
		return "", errors.New("invalid source version or guest digest")
	}

	for _, name := range []string{sourceChecksums, sourceNotices} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			return "", fmt.Errorf("source stat: %w", err)
		}

		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("unverified or special source file: %s", name)
		}
	}

	sums, err := checksums(dir)
	if err != nil {
		return "", err
	}

	notices, err := readSmall(filepath.Join(dir, sourceNotices))
	if err != nil {
		return "", err
	}

	if len(notices) == 0 || fmt.Sprintf("%x", sha256.Sum256(notices)) != sums[sourceNotices] {
		return "", errors.New("empty source notices or checksum mismatch")
	}

	if err := os.Mkdir(out, 0o700); err != nil {
		return "", fmt.Errorf("create source layout: %w", err)
	}

	if err := os.MkdirAll(filepath.Join(out, "blobs", "sha256"), 0o700); err != nil {
		return "", fmt.Errorf("create source blobs: %w", err)
	}

	var manifest v1.Manifest

	manifest.SchemaVersion, manifest.MediaType = 2, types.OCIManifestSchema1
	manifest.Annotations = map[string]string{versionKey: version, sourceGuestKey: guestDigest}

	for _, arch := range []string{sourceAMD64, sourceARM64} {
		name := "packages/" + arch + ".tsv"

		desc, err := packLayer(ctx, filepath.Join(dir, name), out, sums[name], packagesType, maxMetadata)
		if err != nil {
			return "", err
		}

		desc.Annotations = map[string]string{sourceArchKey: arch}
		manifest.Layers = append(manifest.Layers, desc)
	}

	desc, err := sourceTar(ctx, dir, out, sums)
	if err != nil {
		return "", err
	}

	manifest.Layers = append(manifest.Layers, desc)

	manifest.Config, err = writeJSON(out, v1.ConfigFile{}, types.OCIConfigJSON)
	if err != nil {
		return "", err
	}

	desc, err = writeJSON(out, manifest, types.OCIManifestSchema1)
	if err != nil {
		return "", err
	}

	var top v1.IndexManifest

	top.SchemaVersion, top.MediaType, top.Manifests = 2, types.OCIImageIndex, []v1.Descriptor{desc}

	data, err := json.Marshal(top)
	if err != nil {
		return "", fmt.Errorf("encode source index: %w", err)
	}

	if err := os.WriteFile(filepath.Join(out, "index.json"), data, 0o600); err != nil {
		return "", fmt.Errorf("write source index: %w", err)
	}

	if err := os.WriteFile(
		filepath.Join(out, "oci-layout"),
		[]byte(`{"imageLayoutVersion":"1.0.0"}`),
		0o600,
	); err != nil {
		return "", fmt.Errorf("write source layout marker: %w", err)
	}

	return desc.Digest.String(), nil
}

func sourceTar(ctx context.Context, dir, out string, sums map[string]string) (v1.Descriptor, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return v1.Descriptor{}, fmt.Errorf("open source root: %w", err)
	}
	defer func() { _ = root.Close() }()

	file, err := os.CreateTemp(filepath.Join(out, "blobs", "sha256"), ".source-")
	if err != nil {
		return v1.Descriptor{}, fmt.Errorf("create source tar: %w", err)
	}
	defer func() { _ = os.Remove(file.Name()) }()

	hash := sha256.New()
	zipped := gzip.NewWriter(io.MultiWriter(file, hash))
	archive := tar.NewWriter(zipped)
	seen := make(map[string]bool)
	walkErr := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk source: %w", walkErr)
		}

		if entry.IsDir() {
			return nil
		}

		name, err := filepath.Rel(dir, path)
		if err != nil {
			return fmt.Errorf("relative source path: %w", err)
		}

		name = filepath.ToSlash(name)

		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("source stat: %w", err)
		}

		if !info.Mode().IsRegular() || (!validHash("sha256:"+sums[name]) && name != sourceChecksums) {
			return fmt.Errorf("unverified or special source file: %s", name)
		}

		var header tar.Header

		header.Name, header.Mode, header.Size = name, 0o644, info.Size()
		if info.Mode().Perm()&0o111 != 0 {
			header.Mode = 0o755
		}

		if err := archive.WriteHeader(&header); err != nil {
			return fmt.Errorf("source tar header: %w", err)
		}

		input, err := root.Open(name)
		if err != nil {
			return fmt.Errorf("open source: %w", err)
		}

		digest := sha256.New()

		_, copyErr := io.Copy(io.MultiWriter(archive, digest), contextReader{ctx: ctx, reader: input})
		if err := errors.Join(copyErr, input.Close()); err != nil {
			return fmt.Errorf("copy source: %w", err)
		}

		if name != "SHA256SUMS" && fmt.Sprintf("%x", digest.Sum(nil)) != sums[name] {
			return fmt.Errorf("source checksum mismatch: %s", name)
		}

		seen[name] = true

		return nil
	})
	closeErr := errors.Join(archive.Close(), zipped.Close())
	stat, statErr := file.Stat() // Include the gzip trailer in the descriptor size.

	if err := errors.Join(walkErr, closeErr, statErr, file.Close()); err != nil {
		return v1.Descriptor{}, fmt.Errorf("write source tar: %w", err)
	}

	for name := range sums {
		if !seen[name] {
			return v1.Descriptor{}, fmt.Errorf("missing source file: %s", name)
		}
	}

	digest := v1.Hash{Algorithm: sourceHashAlgorithm, Hex: fmt.Sprintf("%x", hash.Sum(nil))}
	if err := os.Rename(file.Name(), filepath.Join(out, "blobs", "sha256", digest.Hex)); err != nil {
		return v1.Descriptor{}, fmt.Errorf("install source tar: %w", err)
	}

	var desc v1.Descriptor

	desc.MediaType, desc.Digest, desc.Size = types.OCILayer, digest, stat.Size()

	return desc, nil
}
