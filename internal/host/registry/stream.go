package registry

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/albertsko/sbxr/internal/host/image"
)

func stream(ctx context.Context, p *remote.Puller, repo name.Repository, d *remote.Descriptor, limit int64) (*image.Archive, error) {
	ctx, cancel := context.WithCancel(ctx)
	r, w := io.Pipe()
	done := make(chan struct{})

	go func() {
		defer close(done)

		_ = w.CloseWithError(writeLayout(ctx, tar.NewWriter(w), p, repo, d))
	}()

	a, err := image.OpenArchive(r, limit)

	cancel()

	_ = r.Close()

	<-done

	if err != nil {
		return nil, fmt.Errorf("verify registry image: %w", err)
	}

	return a, nil
}

func writeLayout(ctx context.Context, tw *tar.Writer, p *remote.Puller, repo name.Repository, d *remote.Descriptor) error {
	var m v1.Manifest
	if err := json.Unmarshal(d.Manifest, &m); err != nil {
		return fmt.Errorf("decode registry manifest: %w", err)
	}

	if !d.MediaType.IsImage() || m.MediaType != "" && m.MediaType != d.MediaType ||
		m.SchemaVersion != 2 || m.Layers == nil || len(m.Layers) > 1024 || m.Config.Size > 4<<20 {
		return errors.New("invalid registry manifest")
	}

	index := fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"mediaType":%q,"digest":%q,"size":%d}]}`, d.MediaType, d.Digest.String(), d.Size)

	for path, content := range map[string][]byte{
		"oci-layout":                   []byte(`{"imageLayoutVersion":"1.0.0"}`),
		"index.json":                   []byte(index),
		"blobs/sha256/" + d.Digest.Hex: d.Manifest,
	} {
		if err := entry(tw, path, int64(len(content)), bytes.NewReader(content)); err != nil {
			return err
		}
	}

	seen := make(map[v1.Hash]bool)

	for _, blob := range append([]v1.Descriptor{m.Config}, m.Layers...) {
		if seen[blob.Digest] {
			continue
		}

		seen[blob.Digest] = true
		if err := writeBlob(ctx, tw, p, repo, blob); err != nil {
			return err
		}
	}

	if err := tw.Close(); err != nil {
		return fmt.Errorf("finish registry archive: %w", err)
	}

	return nil
}

func writeBlob(ctx context.Context, tw *tar.Writer, p *remote.Puller, repo name.Repository, blob v1.Descriptor) error {
	if blob.Digest.Algorithm != "sha256" || blob.Size < 0 {
		return errors.New("invalid registry blob descriptor")
	}

	layer, err := p.Layer(ctx, repo.Digest(blob.Digest.String()))
	if err != nil {
		return fmt.Errorf("resolve registry blob: %w", err)
	}

	body, err := layer.Compressed()
	if err != nil {
		return fmt.Errorf("open registry blob: %w", err)
	}

	err = entry(tw, "blobs/sha256/"+blob.Digest.Hex, blob.Size, body)

	return errors.Join(err, body.Close())
}

func entry(tw *tar.Writer, path string, size int64, src io.Reader) error {
	var header tar.Header

	header.Name, header.Size, header.Mode = path, size, 0o600

	if err := tw.WriteHeader(&header); err != nil {
		return fmt.Errorf("write registry archive header: %w", err)
	}

	if _, err := io.Copy(tw, src); err != nil {
		return fmt.Errorf("write registry archive entry: %w", err)
	}

	return nil
}
