// Package oci resolves Linux images and caches verified registry content.
package oci

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Pull resolves an image reference for the requested Linux architecture.
func Pull(ctx context.Context, cache, ref, arch string) (vm.Image, []proto.Layer, error) {
	parsed, err := name.ParseReference(ref)
	if err != nil {
		return vm.Image{}, nil, fmt.Errorf("parse image reference: %w", err)
	}

	opts := []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain)}

	desc, err := remote.Get(parsed, opts...)
	if err != nil {
		return vm.Image{}, nil, fmt.Errorf("resolve image: %w", err)
	}

	desc, err = selectManifest(parsed, desc, arch, opts)
	if err != nil {
		return vm.Image{}, nil, err
	}

	manifest, config, err := readImage(desc, arch)
	if err != nil {
		return vm.Image{}, nil, err
	}

	layers := make([]proto.Layer, 0, len(manifest.Layers))
	for i, layer := range manifest.Layers {
		if err := cacheBlob(ctx, cache, parsed, layer, opts); err != nil {
			return vm.Image{}, nil, err
		}

		layers = append(
			layers,
			proto.Layer{
				Digest:    layer.Digest.String(),
				DiffID:    config.RootFS.DiffIDs[i].String(),
				MediaType: string(layer.MediaType),
				Size:      layer.Size,
			},
		)
	}

	return vm.Image{Ref: ref, Digest: desc.Digest.String(), Config: vm.ImageConfig{
		Entrypoint: config.Config.Entrypoint, Cmd: config.Config.Cmd, Env: config.Config.Env,
		WorkingDir: config.Config.WorkingDir, User: config.Config.User, StopSignal: config.Config.StopSignal,
	}}, layers, nil
}

func selectManifest(
	ref name.Reference,
	desc *remote.Descriptor,
	arch string,
	opts []remote.Option,
) (*remote.Descriptor, error) {
	if err := verifyBytes(desc.Manifest, desc.Descriptor); err != nil {
		return nil, err
	}

	if desc.MediaType != types.OCIImageIndex && desc.MediaType != types.DockerManifestList {
		return desc, nil
	}

	var index v1.IndexManifest
	if err := json.Unmarshal(desc.Manifest, &index); err != nil {
		return nil, fmt.Errorf("decode image index: %w", err)
	}

	if index.SchemaVersion != 2 {
		return nil, fmt.Errorf("unsupported index schema %d", index.SchemaVersion)
	}

	if index.MediaType != "" && index.MediaType != desc.MediaType {
		return nil, fmt.Errorf("index body media type mismatch")
	}

	for _, child := range index.Manifests {
		if child.Platform == nil || child.Platform.OS != "linux" || child.Platform.Architecture != arch {
			continue
		}

		selected, err := remote.Get(ref.Context().Digest(child.Digest.String()), opts...)
		if err != nil {
			return nil, fmt.Errorf("fetch child manifest: %w", err)
		}

		if err := verifyBytes(selected.Manifest, child); err != nil {
			return nil, err
		}

		if selected.MediaType != child.MediaType {
			return nil, fmt.Errorf("child manifest media type mismatch")
		}

		return selected, nil
	}

	return nil, fmt.Errorf("no linux/%s image in index", arch)
}

func readImage(desc *remote.Descriptor, arch string) (*v1.Manifest, *v1.ConfigFile, error) {
	if desc.MediaType != types.OCIManifestSchema1 && desc.MediaType != types.DockerManifestSchema2 {
		return nil, nil, fmt.Errorf("unsupported manifest type %q", desc.MediaType)
	}

	var manifest v1.Manifest
	if err := json.Unmarshal(desc.Manifest, &manifest); err != nil {
		return nil, nil, fmt.Errorf("decode manifest: %w", err)
	}

	if manifest.SchemaVersion != 2 {
		return nil, nil, fmt.Errorf("unsupported manifest schema %d", manifest.SchemaVersion)
	}

	if manifest.MediaType != "" && manifest.MediaType != desc.MediaType {
		return nil, nil, fmt.Errorf("manifest body media type mismatch")
	}

	if manifest.Config.MediaType != types.OCIConfigJSON && manifest.Config.MediaType != types.DockerConfigJSON {
		return nil, nil, fmt.Errorf("unsupported config type %q", manifest.Config.MediaType)
	}

	img, err := desc.Image()
	if err != nil {
		return nil, nil, fmt.Errorf("read image: %w", err)
	}

	raw, err := img.RawConfigFile()
	if err != nil {
		return nil, nil, fmt.Errorf("read image config: %w", err)
	}

	if err := verifyBytes(raw, manifest.Config); err != nil {
		return nil, nil, err
	}

	var config v1.ConfigFile
	if err := json.Unmarshal(raw, &config); err != nil {
		return nil, nil, fmt.Errorf("decode config: %w", err)
	}

	if config.OS != "linux" || config.Architecture != arch {
		return nil, nil, fmt.Errorf(
			"image platform %s/%s does not match linux/%s",
			config.OS,
			config.Architecture,
			arch,
		)
	}

	if config.RootFS.Type != "layers" || len(config.RootFS.DiffIDs) != len(manifest.Layers) {
		return nil, nil, fmt.Errorf("rootfs must pair each layer with a DiffID")
	}

	for _, diffID := range config.RootFS.DiffIDs {
		if diffID.Algorithm != digestAlgorithm {
			return nil, nil, fmt.Errorf("unsupported DiffID algorithm %q", diffID.Algorithm)
		}
	}

	for _, layer := range manifest.Layers {
		switch string(layer.MediaType) {
		case string(types.OCILayer), string(types.OCILayerZStd), string(types.OCIUncompressedLayer),
			string(types.DockerLayer), string(types.DockerUncompressedLayer):
		default:
			return nil, nil, fmt.Errorf("unsupported layer type %q", layer.MediaType)
		}
	}

	return &manifest, &config, nil
}
