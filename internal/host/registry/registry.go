// Package registry streams HTTPS registry images into the archive verifier.
package registry

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"runtime"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/albertsko/sbxr/internal/host/image"
)

// ErrMissing means the registry did not have the requested repository or manifest.
var ErrMissing = errors.New("registry image not found")

type httpsOnly struct{ base http.RoundTripper }

func (t httpsOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	// The registry client otherwise permits HTTP for local hosts.
	if req.URL.Scheme != "https" {
		return nil, errors.New("registry requests require HTTPS")
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("registry HTTPS request: %w", err)
	}

	return resp, nil
}

// Open resolves ref once and verifies the native Linux image before returning it.
func Open(ctx context.Context, ref string, limit int64) (*image.Archive, error) {
	return open(ctx, ref, limit, remote.DefaultTransport, authn.DefaultKeychain)
}

func open(ctx context.Context, ref string, limit int64, base http.RoundTripper, keys authn.Keychain) (*image.Archive, error) {
	r, err := name.ParseReference(ref)
	if err != nil {
		return nil, fmt.Errorf("parse registry reference: %w", err)
	}

	p, err := remote.NewPuller(remote.WithTransport(httpsOnly{base}), remote.WithAuthFromKeychain(keys))
	if err != nil {
		return nil, fmt.Errorf("initialize registry client: %w", err)
	}

	d, err := p.Get(ctx, r)
	if err != nil {
		if missing(err, r) {
			return nil, fmt.Errorf("%w: %s", ErrMissing, r)
		}

		return nil, fmt.Errorf("resolve registry image: %w", err)
	}

	repo := r.Context()

	for depth := 0; d.MediaType.IsIndex(); depth++ {
		if depth >= 4 {
			return nil, errors.New("deeply nested registry index")
		}

		child, err := native(d)
		if err != nil {
			return nil, err
		}

		d, err = p.Get(ctx, repo.Digest(child.Digest.String()))
		if err != nil {
			return nil, fmt.Errorf("fetch indexed manifest: %w", err)
		}

		if d.Size != child.Size || d.MediaType != child.MediaType {
			return nil, errors.New("registry manifest disagrees with index")
		}
	}

	return stream(ctx, p, repo, d, limit)
}

func missing(err error, ref name.Reference) bool {
	e, ok := errors.AsType[*transport.Error](err)
	if !ok || e.StatusCode != http.StatusNotFound || len(e.Errors) == 0 || e.Request == nil {
		return false
	}

	repo := ref.Context()
	if e.Request.URL.Host != repo.RegistryStr() || e.Request.URL.Path != "/v2/"+repo.RepositoryStr()+"/manifests/"+ref.Identifier() {
		return false
	}

	for _, diagnostic := range e.Errors {
		if diagnostic.Code != transport.ManifestUnknownErrorCode && diagnostic.Code != transport.NameUnknownErrorCode {
			return false
		}
	}

	return true
}

func native(d *remote.Descriptor) (v1.Descriptor, error) {
	var idx v1.IndexManifest
	if err := json.Unmarshal(d.Manifest, &idx); err != nil {
		return v1.Descriptor{}, fmt.Errorf("decode registry index: %w", err)
	}

	if idx.SchemaVersion != 2 || idx.MediaType != "" && idx.MediaType != d.MediaType {
		return v1.Descriptor{}, errors.New("invalid registry index")
	}

	var selected v1.Descriptor

	for _, child := range idx.Manifests {
		if p := child.Platform; p != nil && !compatible(p) {
			continue
		}

		if selected.Digest != (v1.Hash{}) && selected.Digest != child.Digest {
			return v1.Descriptor{}, errors.New("ambiguous registry image index")
		}

		selected = child
	}

	if selected.Digest.Algorithm != "sha256" {
		return v1.Descriptor{}, fmt.Errorf("no compatible linux/%s image with SHA-256 digest", runtime.GOARCH)
	}

	return selected, nil
}

func compatible(p *v1.Platform) bool {
	return p.OS == "linux" && p.Architecture == runtime.GOARCH &&
		(p.Variant == "" || runtime.GOARCH == "arm64" && p.Variant == "v8" ||
			runtime.GOARCH == "amd64" && p.Variant == "v1")
}
