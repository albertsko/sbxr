package guestdist

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"golang.org/x/mod/semver"
)

// Release binds the two immutable layouts to the approved candidate record.
type Release struct {
	Tag          string            `json:"tag"`
	GuestDigest  string            `json:"guest_digest"`
	SourceDigest string            `json:"source_digest"`
	GuestHashes  map[string]string `json:"guest_hashes"`
	GuestLayout  string            `json:"-"`
	SourceLayout string            `json:"-"`
}

// VerifyRelease checks both layouts without registry access or guest selection.
func VerifyRelease(ctx context.Context, r Release) error {
	if !validVersion(r.Tag) || !validHash(r.GuestDigest) || !validHash(r.SourceDigest) {
		return errors.New("invalid release identity")
	}

	guest, err := layout.FromPath(r.GuestLayout)
	if err != nil {
		return fmt.Errorf("guest layout: %w", err)
	}

	top, err := guest.ImageIndex()
	if err != nil {
		return fmt.Errorf("guest layout index: %w", err)
	}

	index, err := top.ImageIndex(v1.Hash{Algorithm: sourceHashAlgorithm, Hex: r.GuestDigest[7:]})
	if err != nil {
		return fmt.Errorf("guest index: %w", err)
	}

	if err := verifyReleaseIndex(ctx, index, r); err != nil {
		return err
	}

	source, err := layout.FromPath(r.SourceLayout)
	if err != nil {
		return fmt.Errorf("source layout: %w", err)
	}

	image, err := source.Image(v1.Hash{Algorithm: sourceHashAlgorithm, Hex: r.SourceDigest[7:]})
	if err != nil {
		return fmt.Errorf("source image: %w", err)
	}

	return verifyReleaseSource(ctx, image, r)
}

func verifyReleaseSource(ctx context.Context, image v1.Image, r Release) error {
	raw, err := image.RawManifest()
	if err != nil {
		return fmt.Errorf("source manifest: %w", err)
	}

	if fmt.Sprintf("sha256:%x", sha256.Sum256(raw)) != r.SourceDigest {
		return errors.New("source digest mismatch")
	}

	manifest, err := image.Manifest()
	if err != nil {
		return fmt.Errorf("source metadata: %w", err)
	}

	if manifest.Annotations[versionKey] != r.Tag {
		return errors.New("source version mismatch")
	}

	for _, arch := range []string{sourceAMD64, sourceARM64} {
		if _, err := SourcePackages(ctx, image, r.GuestDigest, arch); err != nil {
			return err
		}
	}

	return verifyReleaseImage(ctx, image)
}

func verifyReleaseIndex(ctx context.Context, index v1.ImageIndex, r Release) error {
	raw, err := index.RawManifest()
	if err != nil {
		return fmt.Errorf("guest index bytes: %w", err)
	}

	if fmt.Sprintf("sha256:%x", sha256.Sum256(raw)) != r.GuestDigest {
		return errors.New("guest index digest mismatch")
	}

	manifest, err := index.IndexManifest()
	if err != nil {
		return fmt.Errorf("guest index metadata: %w", err)
	}

	if manifest.Annotations[versionKey] != r.Tag || len(r.GuestHashes) != 4 {
		return errors.New("guest version or raw hash set mismatch")
	}

	for _, arch := range []string{sourceAMD64, sourceARM64} {
		child, err := selectChild(manifest, arch)
		if err != nil {
			return err
		}

		image, err := index.Image(child.Digest)
		if err != nil {
			return fmt.Errorf("guest child: %w", err)
		}

		data, err := image.RawManifest()
		if err != nil {
			return fmt.Errorf("guest child bytes: %w", err)
		}

		if err := verifyMetadata(data, child); err != nil {
			return err
		}

		meta, err := image.Manifest()
		if err != nil {
			return fmt.Errorf("guest child metadata: %w", err)
		}

		if err := validate(manifest, meta, arch); err != nil {
			return err
		}

		for i, file := range []string{"kernel", "root.ext4"} {
			if meta.Layers[i].Annotations[rawSHA] != "sha256:"+r.GuestHashes["linux-"+arch+"/"+file] {
				return fmt.Errorf("guest raw hash mismatch: %s/%s", arch, file)
			}
		}

		if err := verifyReleaseImage(ctx, image); err != nil {
			return err
		}
	}

	return nil
}

func verifyReleaseImage(ctx context.Context, image v1.Image) error {
	manifest, err := image.Manifest()
	if err != nil {
		return fmt.Errorf("image manifest: %w", err)
	}

	config, err := image.RawConfigFile()
	if err != nil {
		return fmt.Errorf("image config: %w", err)
	}

	if err := verifyMetadata(config, manifest.Config); err != nil {
		return err
	}

	for _, desc := range manifest.Layers {
		layer, err := image.LayerByDigest(desc.Digest)
		if err != nil {
			return fmt.Errorf("image layer: %w", err)
		}

		reader, err := layer.Compressed()
		if err != nil {
			return fmt.Errorf("open image layer: %w", err)
		}

		hash := sha256.New()

		size, copyErr := io.Copy(hash, contextReader{ctx: ctx, reader: reader})
		if err := errors.Join(copyErr, reader.Close()); err != nil {
			return fmt.Errorf("verify image layer: %w", err)
		}

		if size != desc.Size || fmt.Sprintf("sha256:%x", hash.Sum(nil)) != desc.Digest.String() {
			return errors.New("image layer digest or size mismatch")
		}
	}

	return nil
}

// PublishRelease publishes sources before guests, with anonymous byte verification.
// The protected workflow serializes writers to the moving compatibility tag.
func PublishRelease(ctx context.Context, r Release) error {
	return (client{repo: Repository, transport: nil}).publishRelease(ctx, r, authn.DefaultKeychain)
}

func (c client) releaseCollision(
	ctx context.Context,
	tag, digest string,
	keychain authn.Keychain,
) (*remote.Descriptor, error) {
	ref, err := name.NewTag(c.repo + ":" + tag)
	if err != nil {
		return nil, fmt.Errorf("release tag: %w", err)
	}

	opts := append(c.options(ctx), remote.WithAuthFromKeychain(keychain))

	got, err := remote.Get(ref, opts...)
	if response, ok := errors.AsType[*transport.Error](err); ok && response.StatusCode == http.StatusNotFound {
		return nil, nil //nolint:nilnil // An absent tag is a successful collision preflight.
	}

	if err != nil {
		return nil, fmt.Errorf("release collision lookup: %w", err)
	}

	if digest != "" && got.Digest.String() != digest {
		return nil, fmt.Errorf("immutable tag collision: %s", tag)
	}

	return got, nil
}

func (c client) publishRelease(ctx context.Context, r Release, keychain authn.Keychain) error {
	if err := VerifyRelease(ctx, r); err != nil {
		return err
	}

	for tag, digest := range map[string]string{r.Tag + "-source": r.SourceDigest, r.Tag: r.GuestDigest} {
		if _, err := c.releaseCollision(ctx, tag, digest, keychain); err != nil {
			return err
		}
	}

	current, err := c.releaseCollision(ctx, "compat-1", "", keychain)
	if err != nil {
		return err
	}

	if current != nil && current.Digest.String() != r.GuestDigest {
		index, err := current.ImageIndex()
		if err != nil {
			return fmt.Errorf("compat index: %w", err)
		}

		meta, err := index.IndexManifest()
		if err != nil {
			return fmt.Errorf("compat metadata: %w", err)
		}

		if !validVersion(meta.Annotations[versionKey]) || semver.Compare(meta.Annotations[versionKey], r.Tag) >= 0 {
			return errors.New("refusing same-version collision or older compatibility promotion")
		}
	}

	if err := c.push(ctx, r.SourceLayout, r.Tag+"-source", keychain); err != nil {
		return err
	}

	sourceRef, err := name.NewDigest(c.repo + "@" + r.SourceDigest)
	if err != nil {
		return fmt.Errorf("source reference: %w", err)
	}

	image, err := remote.Image(sourceRef, append(c.options(ctx), remote.WithAuth(authn.Anonymous))...)
	if err != nil {
		return fmt.Errorf("anonymous source pull (make package public, then retry these same artifacts): %w", err)
	}

	if err := verifyReleaseSource(ctx, image, r); err != nil {
		return err
	}

	if err := c.push(ctx, r.GuestLayout, r.Tag, keychain); err != nil {
		return err
	}

	guestRef, err := name.NewDigest(c.repo + "@" + r.GuestDigest)
	if err != nil {
		return fmt.Errorf("guest reference: %w", err)
	}

	index, err := remote.Index(guestRef, append(c.options(ctx), remote.WithAuth(authn.Anonymous))...)
	if err != nil {
		return fmt.Errorf("anonymous guest pull: %w", err)
	}

	if err := verifyReleaseIndex(ctx, index, r); err != nil {
		return err
	}

	return c.push(ctx, r.GuestLayout, "compat-1", keychain)
}
