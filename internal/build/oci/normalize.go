// Package oci validates and normalizes single-platform kernel builder archives.
package oci

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

const mediaPrefix = "application/vnd.oci.image."

type member struct {
	offset int64
	size   int64
}

type descriptor struct {
	Digest    string `json:"digest"`
	MediaType string `json:"mediaType"`
	Size      int64  `json:"size"`
}

// UnmarshalJSON requires the exact mandatory OCI descriptor keys and non-null values.
func (d *descriptor) UnmarshalJSON(data []byte) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return fmt.Errorf("decode descriptor: %w", err)
	}

	return decodeFields(object, map[string]any{"digest": &d.Digest, "mediaType": &d.MediaType, "size": &d.Size})
}

func decodeFields(object map[string]json.RawMessage, fields map[string]any) error {
	for key, target := range fields {
		value, found := object[key]
		if !found || string(value) == "null" {
			return fmt.Errorf("missing or null metadata field: %s", key)
		}

		if err := json.Unmarshal(value, target); err != nil {
			return fmt.Errorf("decode %s: %w", key, err)
		}
	}

	return nil
}

type archive struct {
	file    *os.File
	members map[string]member
}

// Normalize validates an OCI archive and writes an exclusive normalized destination when supplied.
// Without a destination, it also requires canonical metadata and no unrelated files.
func Normalize(arch, path, destination string) (string, error) {
	source, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open OCI archive: %w", err)
	}
	defer func() { _ = source.Close() }() // Read-only archive.

	input := archive{file: source, members: make(map[string]member)}
	if err := input.scan(); err != nil {
		return "", err
	}

	digest, metadata, blobs, err := input.inspect(arch)
	if err != nil {
		return "", err
	}

	if destination == "" {
		if err := input.checkNormalized(metadata, blobs); err != nil {
			return "", err
		}

		return digest, nil
	}

	if err := input.write(destination, metadata, blobs); err != nil {
		return "", err
	}

	return digest, nil
}

func (a archive) scan() error {
	reader := tar.NewReader(a.file)
	blobName := regexp.MustCompile(`^blobs/sha256/[0-9a-f]{64}$`)
	seen := make(map[string]bool)

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read OCI tar: %w", err)
		}

		name := strings.TrimPrefix(header.Name, "./")
		if header.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
			if header.Name == "./" {
				name = "."
			}
		}

		if !fs.ValidPath(name) {
			return fmt.Errorf("unexpected file: %s", name)
		}

		if seen[name] {
			return fmt.Errorf("unexpected member: %s", name)
		}

		seen[name] = true

		if header.Typeflag == tar.TypeDir {
			continue
		}

		if header.Typeflag != tar.TypeReg {
			return fmt.Errorf("unexpected member: %s", name)
		}

		if name != "index.json" && name != "oci-layout" && name != "manifest.json" && !blobName.MatchString(name) {
			return fmt.Errorf("unexpected file: %s", name)
		}

		offset, err := a.file.Seek(0, io.SeekCurrent)
		if err != nil {
			return fmt.Errorf("locate OCI member: %w", err)
		}

		a.members[name] = member{offset: offset, size: header.Size}
	}
}

func (a archive) readFields(name string, fields map[string]any) error {
	var object map[string]json.RawMessage
	if err := a.readJSON(name, &object); err != nil {
		return err
	}

	return decodeFields(object, fields)
}

func (a archive) readJSON(name string, target any) error {
	info, found := a.members[name]
	if !found {
		return fmt.Errorf("missing metadata: %s", name)
	}

	if info.size >= 4*1024*1024 {
		return fmt.Errorf("oversized metadata: %s", name)
	}

	data, err := io.ReadAll(io.NewSectionReader(a.file, info.offset, info.size))
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}

	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("decode %s: %w", name, err)
	}

	return nil
}

func (a archive) blob(desc descriptor, media string) (string, error) {
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(desc.Digest) {
		return "", fmt.Errorf("invalid digest: %s", desc.Digest)
	}

	name := "blobs/sha256/" + strings.TrimPrefix(desc.Digest, "sha256:")

	info, found := a.members[name]
	if !found || desc.MediaType != mediaPrefix+media || desc.Size != info.size {
		return "", fmt.Errorf("invalid blob descriptor: %s", name)
	}

	hash := sha256.New()
	if _, err := io.Copy(hash, io.NewSectionReader(a.file, info.offset, info.size)); err != nil {
		return "", fmt.Errorf("hash %s: %w", name, err)
	}

	if fmt.Sprintf("sha256:%x", hash.Sum(nil)) != desc.Digest {
		return "", fmt.Errorf("digest mismatch: %s", name)
	}

	return name, nil
}

func (a archive) inspect(arch string) (string, map[string]any, []string, error) {
	var layout struct {
		Version string `json:"imageLayoutVersion"`
	}
	if err := a.readFields("oci-layout", map[string]any{"imageLayoutVersion": &layout.Version}); err != nil {
		return "", nil, nil, err
	}

	if layout.Version != "1.0.0" {
		return "", nil, nil, errors.New("wrong OCI layout")
	}

	var index struct {
		Manifests []descriptor `json:"manifests"`
	}
	if err := a.readFields("index.json", map[string]any{"manifests": &index.Manifests}); err != nil {
		return "", nil, nil, err
	}

	if len(index.Manifests) != 1 {
		return "", nil, nil, errors.New("expected one manifest")
	}

	desc := index.Manifests[0]

	manifestPath, err := a.blob(desc, "manifest.v1+json")
	if err != nil {
		return "", nil, nil, err
	}

	var manifest struct {
		Config descriptor   `json:"config"`
		Layers []descriptor `json:"layers"`
	}

	err = a.readFields(manifestPath, map[string]any{"config": &manifest.Config, "layers": &manifest.Layers})
	if err != nil {
		return "", nil, nil, err
	}

	configPath, err := a.blob(manifest.Config, "config.v1+json")
	if err != nil {
		return "", nil, nil, err
	}

	var config struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	}

	err = a.readFields(configPath, map[string]any{"os": &config.OS, "architecture": &config.Architecture})
	if err != nil {
		return "", nil, nil, err
	}

	if config.OS != "linux" || config.Architecture != arch {
		return "", nil, nil, errors.New("wrong platform")
	}

	if len(manifest.Layers) != 1 {
		return "", nil, nil, errors.New("expected one layer")
	}

	layerPath, err := a.blob(manifest.Layers[0], "layer.v1.tar+gzip")
	if err != nil {
		return "", nil, nil, err
	}

	tag := "native-" + arch
	entry := map[string]any{
		"digest": desc.Digest, "mediaType": desc.MediaType, "size": desc.Size,
		"platform": map[string]string{"os": "linux", "architecture": arch},
		"annotations": map[string]string{
			"io.containerd.image.name":          "docker.io/library/sbxr-kernel-builder:" + tag,
			"org.opencontainers.image.ref.name": tag,
		},
	}
	metadata := map[string]any{
		"index.json": map[string]any{"schemaVersion": 2, "manifests": []any{entry}},
		"oci-layout": map[string]string{"imageLayoutVersion": "1.0.0"},
	}

	blobs := []string{manifestPath, configPath, layerPath}
	slices.Sort(blobs)

	return desc.Digest, metadata, slices.Compact(blobs), nil
}

func (a archive) checkNormalized(metadata map[string]any, blobs []string) error {
	if len(a.members) != len(blobs)+len(metadata) {
		return errors.New("archive contains unrelated files")
	}

	for name := range a.members {
		if _, found := metadata[name]; !found && !slices.Contains(blobs, name) {
			return errors.New("archive contains unrelated files")
		}
	}

	for name, expected := range metadata {
		var actual any
		if err := a.readJSON(name, &actual); err != nil {
			return err
		}

		data, err := json.Marshal(expected)
		if err != nil {
			return fmt.Errorf("encode metadata: %w", err)
		}

		var normalized any
		if err := json.Unmarshal(data, &normalized); err != nil {
			return fmt.Errorf("decode metadata: %w", err)
		}

		if !reflect.DeepEqual(actual, normalized) {
			return fmt.Errorf("unexpected %s", name)
		}
	}

	return nil
}

func (a archive) write(destination string, metadata map[string]any, blobs []string) error {
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create normalized archive: %w", err)
	}
	defer func() { _ = output.Close() }() // Successful writes check Close below.

	writer := tar.NewWriter(output)

	names := append(slices.Clone(blobs), slices.Collect(maps.Keys(metadata))...)
	slices.Sort(names)

	for _, name := range names {
		if err := a.writeMember(writer, name, metadata[name]); err != nil {
			return err
		}
	}

	if err := writer.Close(); err != nil {
		return fmt.Errorf("close normalized tar: %w", err)
	}

	if err := output.Close(); err != nil {
		return fmt.Errorf("close normalized archive: %w", err)
	}

	return nil
}

func (a archive) writeMember(writer *tar.Writer, name string, metadata any) error {
	info := a.members[name]

	var source io.Reader = io.NewSectionReader(a.file, info.offset, info.size)

	size := info.size

	if metadata != nil {
		data, err := json.Marshal(metadata)
		if err != nil {
			return fmt.Errorf("encode %s: %w", name, err)
		}

		source, size = strings.NewReader(string(data)), int64(len(data))
	}

	header := &tar.Header{}

	header.Name, header.Size, header.Mode, header.Format = name, size, 0o644, tar.FormatUSTAR
	if err := writer.WriteHeader(header); err != nil {
		return fmt.Errorf("write %s header: %w", name, err)
	}

	if _, err := io.Copy(writer, source); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}

	return nil
}
