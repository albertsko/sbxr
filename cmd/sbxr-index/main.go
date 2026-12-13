// Command sbxr-index assembles a local index from native Buildx OCI archives.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 3 {
		return errors.New("usage: sbxr-index ARM64.tar AMD64.tar OUTPUT_DIR")
	}

	var index v1.IndexManifest

	index.SchemaVersion = 2
	index.MediaType = types.OCIImageIndex

	for i, arch := range []string{"arm64", "amd64"} {
		child, err := readImage(args[i], arch)
		if err != nil {
			return fmt.Errorf("%s: %w", args[i], err)
		}

		index.Manifests = append(index.Manifests, child)
	}

	if index.Manifests[0].Digest == index.Manifests[1].Digest {
		return errors.New("duplicate image digest")
	}

	data, err := json.Marshal(index)
	if err != nil {
		return fmt.Errorf("encode index: %w", err)
	}

	hash, _, err := v1.SHA256(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("hash index: %w", err)
	}

	dir := args[2]
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // The operator selects the output directory, not the archive.
		return fmt.Errorf("create output directory: %w", err)
	}

	output, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open output directory: %w", err)
	}

	defer func() { _ = output.Close() }()

	if err := output.WriteFile("index.json", data, 0o600); err != nil {
		return fmt.Errorf("write index: %w", err)
	}

	if err := output.WriteFile("digest", []byte(hash.String()+"\n"), 0o600); err != nil {
		return fmt.Errorf("write digest: %w", err)
	}

	return nil
}

func readImage(path, arch string) (v1.Descriptor, error) {
	var zero v1.Descriptor

	file, err := os.Open(path) //nolint:gosec // The operator supplies the input archive path.
	if err != nil {
		return zero, fmt.Errorf("open archive: %w", err)
	}

	defer func() { _ = file.Close() }()

	files, err := scan(file)
	if err != nil {
		return zero, err
	}

	var index v1.IndexManifest
	if err := decode(files["index.json"], &index); err != nil {
		return zero, fmt.Errorf("index.json: %w", err)
	}

	if index.SchemaVersion != 2 || (index.MediaType != "" && index.MediaType != types.OCIImageIndex) || len(index.Manifests) != 1 {
		return zero, errors.New("expected a single-image OCI index")
	}

	child := index.Manifests[0]
	if child.Platform == nil || child.Platform.OS != "linux" || child.Platform.Architecture != arch {
		return zero, fmt.Errorf("expected a linux/%s descriptor", arch)
	}

	var manifest v1.Manifest
	if err := files.verify(child, types.OCIManifestSchema1, &manifest); err != nil {
		return zero, fmt.Errorf("manifest: %w", err)
	}

	if manifest.SchemaVersion != 2 || manifest.MediaType != child.MediaType || len(manifest.Layers) == 0 {
		return zero, errors.New("expected an OCI manifest with layers")
	}

	var config v1.ConfigFile
	if err := files.verify(manifest.Config, types.OCIConfigJSON, &config); err != nil {
		return zero, fmt.Errorf("config: %w", err)
	}

	if config.OS != "linux" || config.Architecture != arch || config.Variant != child.Platform.Variant {
		return zero, fmt.Errorf("config does not match linux/%s descriptor", arch)
	}

	if config.RootFS.Type != "layers" || len(config.RootFS.DiffIDs) != len(manifest.Layers) {
		return zero, errors.New("config does not match the manifest layer count")
	}

	for i, layer := range manifest.Layers {
		if err := files.verifyLayer(layer, config.RootFS.DiffIDs[i]); err != nil {
			return zero, fmt.Errorf("layer %d: %w", i, err)
		}
	}

	return child, nil
}

type archive map[string]*io.SectionReader

// Keep layers on disk. Buildx writes blobs in digest order.
func scan(file *os.File) (archive, error) {
	files := make(archive)
	reader := tar.NewReader(file)

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}

		if err != nil {
			return nil, fmt.Errorf("read tar: %w", err)
		}

		if header.Typeflag == tar.TypeDir {
			continue
		}

		if header.Typeflag != tar.TypeReg || files[header.Name] != nil || len(files) >= 1024 {
			return nil, fmt.Errorf("unexpected or duplicate archive entry %q", header.Name)
		}

		offset, err := file.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, fmt.Errorf("locate %s: %w", header.Name, err)
		}

		files[header.Name] = io.NewSectionReader(file, offset, header.Size)
	}
}

func (files archive) verifyLayer(layer v1.Descriptor, diffID v1.Hash) error {
	if err := files.verify(layer, types.OCILayer, nil); err != nil {
		return err
	}

	entry := files["blobs/sha256/"+layer.Digest.Hex]

	reader, err := gzip.NewReader(io.NewSectionReader(entry, 0, entry.Size()))
	if err != nil {
		return fmt.Errorf("open gzip stream: %w", err)
	}

	defer func() { _ = reader.Close() }()

	const maxLayer = 64 << 30 // Default guest disk capacity.

	hash, size, err := v1.SHA256(io.LimitReader(reader, maxLayer+1))
	if err != nil {
		return fmt.Errorf("decompress layer: %w", err)
	}

	if size > maxLayer || hash != diffID {
		return fmt.Errorf("oversized layer or incorrect diff ID, expected %s", diffID)
	}

	return nil
}

func (files archive) verify(desc v1.Descriptor, media types.MediaType, dst any) error {
	entry := files["blobs/sha256/"+desc.Digest.Hex]
	if desc.MediaType != media || entry == nil || desc.Size <= 0 || desc.Size != entry.Size() {
		return fmt.Errorf("missing blob or invalid descriptor for %s", desc.Digest)
	}

	hash, size, err := v1.SHA256(io.NewSectionReader(entry, 0, entry.Size()))
	if err != nil {
		return fmt.Errorf("hash blob: %w", err)
	}

	if hash != desc.Digest || size != desc.Size {
		return fmt.Errorf("blob does not match %s", desc.Digest)
	}

	if dst == nil {
		return nil
	}

	return decode(entry, dst)
}

func decode(entry *io.SectionReader, dst any) error {
	if entry == nil || entry.Size() > 1<<20 {
		return errors.New("missing or oversized OCI metadata")
	}

	data, err := io.ReadAll(entry)
	if err != nil {
		return fmt.Errorf("read metadata: %w", err)
	}

	if err := json.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("decode metadata: %w", err)
	}

	return nil
}
