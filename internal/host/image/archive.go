// Package image verifies offline OCI and Docker images without extracting guest files.
package image

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"strings"
)

// Archive owns a private, unlinked copy of the verified blobs. Close it after installation.
type Archive struct {
	Digest       string
	Architecture string
	Process      Process

	file   *os.File
	layers []layer
}

// Process preserves the image configuration, including separate default arguments.
type Process struct {
	Entrypoint []string
	Cmd        []string
	Env        []string
	User       string
	WorkingDir string
	StopSignal string
}

type blob struct {
	offset int64
	size   int64
}

type layout struct {
	file     *os.File
	files    map[string]blob
	metadata int64
}

// OpenArchive reads an OCI layout or Docker save tar from a file or stdin. limit independently
// bounds the tar, its stored payloads and the total uncompressed layer bytes.
func OpenArchive(src io.Reader, limit int64) (*Archive, error) {
	if limit <= 0 || limit > 1<<50 {
		return nil, errors.New("invalid archive size limit")
	}

	file, err := os.CreateTemp("", "sbxr-image-*")
	if err != nil {
		return nil, fmt.Errorf("create image spool: %w", err)
	}

	if err := os.Remove(file.Name()); err != nil {
		return nil, errors.Join(err, file.Close())
	}

	l := layout{file: file, files: make(map[string]blob), metadata: 32 << 20}
	if err := l.read(src, limit); err != nil {
		return nil, errors.Join(err, file.Close())
	}

	a, err := l.resolve(limit)
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}

	return a, nil
}

func (a *Archive) Close() error {
	if err := a.file.Close(); err != nil {
		return fmt.Errorf("close image spool: %w", err)
	}

	return nil
}

func (l *layout) read(src io.Reader, limit int64) error {
	input := &io.LimitedReader{R: src, N: limit + 1}
	tr := tar.NewReader(input)

	var offset int64

	for range 65536 {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return checkEnd(input)
		}

		if err != nil {
			return fmt.Errorf("read archive header: %w", err)
		}

		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeDir {
			continue
		}

		if h.Typeflag != tar.TypeReg || len(name) > 512 || name == "." || !fs.ValidPath(name) {
			return fmt.Errorf("invalid archive entry %.512q", name)
		}

		if _, ok := l.files[name]; ok {
			return fmt.Errorf("duplicate archive entry %q", name)
		}

		if h.Size > limit-offset {
			return errors.New("archive exceeds size limit")
		}

		if _, err := io.CopyN(l.file, tr, h.Size); err != nil {
			return fmt.Errorf("store %q: %w", name, err)
		}

		l.files[strings.Clone(name)] = blob{offset: offset, size: h.Size}
		offset += h.Size
	}

	return errors.New("too many archive entries")
}

func checkEnd(input *io.LimitedReader) error {
	var padding [4096]byte

	for {
		n, err := input.Read(padding[:])
		if input.N == 0 {
			return errors.New("archive exceeds size limit")
		}

		for _, b := range padding[:n] {
			if b != 0 {
				return errors.New("unexpected data after archive")
			}
		}

		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read archive padding: %w", err)
		}
	}
}

func (l *layout) decode(name, digest string, out any) error {
	b, ok := l.files[name]
	if !ok {
		return fmt.Errorf("missing %q", name)
	}

	if b.size > 4<<20 || b.size > l.metadata {
		return errors.New("image metadata exceeds size limit")
	}

	l.metadata -= b.size

	data := make([]byte, b.size)
	if _, err := l.file.ReadAt(data, b.offset); err != nil {
		return fmt.Errorf("read %q: %w", name, err)
	}

	if digest != "" && fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != digest {
		return fmt.Errorf("digest mismatch for %q", name)
	}

	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode %q: %w", name, err)
	}

	return nil
}

type platform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant"`
}

func (p platform) native() bool {
	return p.OS == "linux" && p.Architecture == runtime.GOARCH &&
		(p.Variant == "" || runtime.GOARCH == "arm64" && p.Variant == "v8" ||
			runtime.GOARCH == "amd64" && p.Variant == "v1")
}

type descriptor struct {
	MediaType string    `json:"mediaType"`
	Digest    string    `json:"digest"`
	Size      *int64    `json:"size"`
	Platform  *platform `json:"platform"`
}

func (l *layout) lookup(d descriptor) (string, error) {
	sum, ok := strings.CutPrefix(d.Digest, "sha256:")
	if !ok || len(sum) != 64 {
		return "", fmt.Errorf("unsupported digest %.128q", d.Digest)
	}

	name := "blobs/sha256/" + sum
	b, ok := l.files[name]

	if !ok || d.Size == nil || *d.Size != b.size {
		return "", fmt.Errorf("missing or wrong size: %q", name)
	}

	return name, nil
}

func (l *layout) document(d descriptor, out any) error {
	name, err := l.lookup(d)
	if err != nil {
		return err
	}

	return l.decode(name, d.Digest, out)
}

const (
	indexType    = "application/vnd.oci.image.index.v1+json"
	manifestType = "application/vnd.oci.image.manifest.v1+json"
	configType   = "application/vnd.oci.image.config.v1+json"
)

type index struct {
	Version   int          `json:"schemaVersion"`
	MediaType string       `json:"mediaType"`
	Manifests []descriptor `json:"manifests"`
}

type manifest struct {
	Version   int          `json:"schemaVersion"`
	MediaType string       `json:"mediaType"`
	Config    descriptor   `json:"config"`
	Layers    []descriptor `json:"layers"`
}

type config struct {
	platform
	Process Process `json:"config"`
	RootFS  struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

func (l *layout) resolve(limit int64) (*Archive, error) {
	var selected candidate

	// Recent Docker exports include both formats. Never bypass a broken OCI index.
	_, layoutPresent := l.files["oci-layout"]
	_, indexPresent := l.files["index.json"]

	selectArchive := l.selectDocker
	if layoutPresent || indexPresent {
		selectArchive = l.selectOCI
	}

	if err := selectArchive(&selected); err != nil {
		return nil, err
	}

	if selected.digest == "" {
		return nil, fmt.Errorf("no compatible linux/%s image", runtime.GOARCH)
	}

	if err := l.verifyLayers(selected, limit); err != nil {
		return nil, err
	}

	return &Archive{
		Digest: selected.digest, Architecture: runtime.GOARCH, Process: selected.config.Process,
		file: l.file, layers: selected.layers,
	}, nil
}

func (l *layout) selectOCI(selected *candidate) error {
	var header struct {
		Version string `json:"imageLayoutVersion"`
	}

	if err := l.decode("oci-layout", "", &header); err != nil {
		return err
	}

	if header.Version != "1.0.0" {
		return errors.New("unsupported OCI layout version")
	}

	var root index
	if err := l.decode("index.json", "", &root); err != nil {
		return err
	}

	return l.selectImage(root, 0, selected)
}

type candidate struct {
	digest string
	config config
	layers []layer
}

func (l *layout) selectImage(idx index, depth int, selected *candidate) error {
	if depth > 4 || idx.Version != 2 || idx.MediaType != "" && idx.MediaType != indexType && idx.MediaType != dockerIndex {
		return errors.New("invalid or deeply nested image index")
	}

	for _, d := range idx.Manifests {
		if d.Platform != nil && !d.Platform.native() {
			continue
		}

		if d.MediaType == indexType || d.MediaType == dockerIndex {
			var nested index
			if err := l.document(d, &nested); err != nil {
				return err
			}

			if err := l.selectImage(nested, depth+1, selected); err != nil {
				return err
			}

			continue
		}

		c, err := l.candidate(d)
		if err != nil {
			return err
		}

		if !c.config.native() {
			if d.Platform != nil {
				return errors.New("manifest platform disagrees with image config")
			}

			continue
		}

		if selected.digest != "" && selected.digest != c.digest {
			return errors.New("multiple compatible images in archive")
		}

		*selected = c
	}

	return nil
}

func (l *layout) candidate(d descriptor) (candidate, error) {
	if d.MediaType != manifestType && d.MediaType != dockerManifest {
		return candidate{}, errors.New("unsupported image manifest type")
	}

	var m manifest
	if err := l.document(d, &m); err != nil {
		return candidate{}, err
	}

	if m.Version != 2 || m.MediaType != "" && m.MediaType != d.MediaType ||
		m.Config.MediaType != configType && m.Config.MediaType != dockerConfig {
		return candidate{}, errors.New("invalid image manifest or config type")
	}

	var cfg config
	if err := l.document(m.Config, &cfg); err != nil {
		return candidate{}, err
	}

	if m.Layers == nil || !cfg.validLayers(len(m.Layers)) {
		return candidate{}, errors.New("invalid image layer list")
	}

	c := candidate{digest: d.Digest, config: cfg, layers: nil}
	if !cfg.native() {
		return c, nil
	}

	for _, desc := range m.Layers {
		name, err := l.lookup(desc)
		if err != nil {
			return candidate{}, err
		}

		c.layers = append(c.layers, layer{blob: l.files[name], mediaType: desc.MediaType, digest: desc.Digest})
	}

	return c, nil
}

func (c config) validLayers(n int) bool {
	return c.RootFS.Type == "layers" && c.RootFS.DiffIDs != nil && n == len(c.RootFS.DiffIDs) && n <= 1024
}
