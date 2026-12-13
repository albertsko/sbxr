package image

import (
	"errors"
	"fmt"
	"strings"
)

const (
	dockerIndex    = "application/vnd.docker.distribution.manifest.list.v2+json"
	dockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	dockerConfig   = "application/vnd.docker.container.image.v1+json"
	dockerLayer    = "application/vnd.docker.image.rootfs.diff.tar"
)

type dockerImage struct {
	Config string
	Layers []string
}

func (l *layout) selectDocker(selected *candidate) error {
	var images []dockerImage
	if err := l.decode("manifest.json", "", &images); err != nil {
		return err
	}

	for _, img := range images {
		// Docker save identifies the image by the hash of its configuration.
		sum, ok := strings.CutPrefix(img.Config, "blobs/sha256/")
		if !ok {
			sum, ok = strings.CutSuffix(img.Config, ".json")
		}

		if !ok || len(sum) != 64 {
			return fmt.Errorf("invalid Docker config path %.512q", img.Config)
		}

		c := candidate{digest: "sha256:" + sum, config: config{}, layers: nil}
		if err := l.decode(img.Config, c.digest, &c.config); err != nil {
			return err
		}

		if img.Layers == nil || !c.config.validLayers(len(img.Layers)) {
			return errors.New("invalid image layer list")
		}

		if !c.config.native() {
			continue
		}

		if selected.digest != "" {
			return errors.New("multiple compatible images in archive")
		}

		for _, name := range img.Layers {
			entry, err := l.dockerLayer(name)
			if err != nil {
				return err
			}

			c.layers = append(c.layers, entry)
		}

		*selected = c
	}

	return nil
}

func (l *layout) dockerLayer(name string) (layer, error) {
	b, ok := l.files[name]
	if !ok || b.size < 4 {
		return layer{}, fmt.Errorf("missing or truncated Docker layer %.512q", name)
	}

	// Legacy layer.tar paths carry no blob digest. Always verify the config's diff ID.
	entry := layer{blob: b, mediaType: layerType, digest: ""}
	if sum, ok := strings.CutPrefix(name, "blobs/sha256/"); ok {
		entry.digest = "sha256:" + sum
	}

	var magic [4]byte
	if _, err := l.file.ReadAt(magic[:], b.offset); err != nil {
		return layer{}, fmt.Errorf("read Docker layer header: %w", err)
	}

	switch {
	case magic[0] == 0x1f && magic[1] == 0x8b:
		entry.mediaType = layerType + "+gzip"
	case magic == [4]byte{0x28, 0xb5, 0x2f, 0xfd}:
		entry.mediaType = layerType + "+zstd"
	}

	return entry, nil
}
