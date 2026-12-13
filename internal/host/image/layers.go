package image

import (
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"
)

const layerType = "application/vnd.oci.image.layer.v1.tar"

type layer struct {
	blob
	mediaType string
	digest    string
}

func (l *layout) verifyLayers(c candidate, limit int64) error {
	remaining := limit

	for i, entry := range c.layers {
		if entry.size > remaining {
			return errors.New("stored layers exceed size limit")
		}

		remaining -= entry.size

		n, err := entry.verify(l.file, limit, c.config.RootFS.DiffIDs[i])
		if err != nil {
			return fmt.Errorf("verify layer %d: %w", i, err)
		}

		limit -= n
	}

	return nil
}

func (l layer) verify(file *os.File, limit int64, diffID string) (int64, error) {
	compressed, plain := sha256.New(), sha256.New()
	src := io.NewSectionReader(file, l.offset, l.size)

	var n int64

	err := l.stream(io.TeeReader(src, compressed), func(r io.Reader) error {
		copied, err := io.Copy(plain, io.LimitReader(r, limit+1))
		if err != nil {
			return fmt.Errorf("decode layer: %w", err)
		}

		n = copied

		return nil
	})
	if err != nil {
		return 0, err
	}

	if n > limit {
		return 0, errors.New("uncompressed layers exceed size limit")
	}

	if l.digest != "" && fmt.Sprintf("sha256:%x", compressed.Sum(nil)) != l.digest {
		return 0, errors.New("layer digest mismatch")
	}

	if fmt.Sprintf("sha256:%x", plain.Sum(nil)) != diffID {
		return 0, errors.New("layer diff ID mismatch")
	}

	return n, nil
}

// StreamLayers supplies uncompressed tar streams in base-to-top order.
// The installer must isolate extraction and consume each reader before returning.
// Digest verification does not make tar contents safe for host extraction.
func (a *Archive) StreamLayers(install func(io.Reader) error) error {
	for i, l := range a.layers {
		src := io.NewSectionReader(a.file, l.offset, l.size)
		if err := l.stream(src, install); err != nil {
			return fmt.Errorf("install layer %d: %w", i, err)
		}
	}

	return nil
}

func (l layer) stream(src io.Reader, consume func(io.Reader) error) error {
	switch l.mediaType {
	case layerType, dockerLayer:
		return consume(src)
	case layerType + "+gzip", dockerLayer + ".gzip":
		r, err := gzip.NewReader(src)
		if err != nil {
			return fmt.Errorf("open gzip layer: %w", err)
		}

		return errors.Join(consume(r), r.Close())
	case layerType + "+zstd":
		r, err := zstd.NewReader(src, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64<<20))
		if err != nil {
			return fmt.Errorf("open zstd layer: %w", err)
		}

		defer r.Close()

		return consume(r)
	default:
		return fmt.Errorf("unsupported layer type %.128q", l.mediaType)
	}
}
