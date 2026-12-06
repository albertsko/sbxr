// Package guestdist defines the digest-pinned guest distribution contract.
package guestdist

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"golang.org/x/mod/semver"
)

const (
	// Compatibility describes the guest boot contract, not the agent protocol.
	Compatibility = 1
	// Repository is the only registry repository used by installed clients.
	Repository = "ghcr.io/albertsko/sbxr-guest"
	// UpgradeTag is the moving tag for compatible guest upgrades.
	UpgradeTag                  = "compat-1"
	versionKey                  = "org.opencontainers.image.version"
	compatKey                   = "io.sbxr.compatibility"
	rawSHA                      = "io.sbxr.raw.sha256"
	rawSize                     = "io.sbxr.raw.size"
	noticesKey                  = "io.sbxr.notices"
	kernelType  types.MediaType = "application/vnd.sbxr.kernel.v1"
	rootType    types.MediaType = "application/vnd.sbxr.root.ext4.v1+gzip"
	maxMetadata                 = 1 << 20
	maxKernel                   = 256 << 20
	maxRoot                     = 8 << 30
	guestOS                     = "linux"
)

// Ref identifies a release by the guest index digest.
type Ref struct {
	Version       string
	Compatibility int
	Digest        string
}

// Payload contains verified local boot file paths.
type Payload struct {
	Kernel string
	Root   string
}

type client struct {
	repo      string
	transport http.RoundTripper
}

type artifact struct {
	ref        Ref
	index      *v1.IndexManifest
	manifest   *v1.Manifest
	image      v1.Image
	indexData  []byte
	childData  []byte
	configData []byte
}

func annotations(version string) map[string]string {
	return map[string]string{versionKey: version, compatKey: strconv.Itoa(Compatibility)}
}

func validVersion(version string) bool {
	return semver.IsValid(version) && semver.Canonical(version) != "" &&
		strings.Count(strings.SplitN(strings.SplitN(version, "+", 2)[0], "-", 2)[0], ".") == 2
}

func validHash(hash string) bool {
	if len(hash) != 71 || !strings.HasPrefix(hash, "sha256:") {
		return false
	}

	for _, c := range hash[7:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

// Pack writes a new OCI layout and returns its guest index digest.
func Pack(ctx context.Context, version, images, out string) (string, error) {
	if !validVersion(version) {
		return "", fmt.Errorf("invalid release version %q", version)
	}

	if err := os.Mkdir(out, 0o700); err != nil {
		return "", fmt.Errorf("create new layout: %w", err)
	}

	if err := os.MkdirAll(filepath.Join(out, "blobs", "sha256"), 0o700); err != nil {
		return "", fmt.Errorf("create blob directory: %w", err)
	}

	var index v1.IndexManifest

	index.SchemaVersion, index.MediaType, index.Annotations = 2, types.OCIImageIndex, annotations(version)
	for _, arch := range []string{"amd64", "arm64"} {
		child, err := packChild(ctx, version, filepath.Join(images, "linux-"+arch), out, arch)
		if err != nil {
			return "", fmt.Errorf("pack %s: %w", arch, err)
		}

		index.Manifests = append(index.Manifests, child)
	}

	desc, err := writeJSON(out, index, types.OCIImageIndex)
	if err != nil {
		return "", err
	}

	var top v1.IndexManifest

	top.SchemaVersion, top.MediaType, top.Manifests = 2, types.OCIImageIndex, []v1.Descriptor{desc}

	data, err := json.Marshal(top)
	if err != nil {
		return "", fmt.Errorf("encode layout index: %w", err)
	}

	if err := os.WriteFile(filepath.Join(out, "index.json"), data, 0o600); err != nil {
		return "", fmt.Errorf("write layout index: %w", err)
	}

	if err := os.WriteFile(
		filepath.Join(out, "oci-layout"),
		[]byte(`{"imageLayoutVersion":"1.0.0"}`),
		0o600,
	); err != nil {
		return "", fmt.Errorf("write layout marker: %w", err)
	}

	return desc.Digest.String(), nil
}

func packChild(ctx context.Context, version, dir, out, arch string) (v1.Descriptor, error) {
	sums, err := checksums(dir)
	if err != nil {
		return v1.Descriptor{}, err
	}

	notices, err := readSmall(filepath.Join(dir, "THIRD-PARTY.md"))
	if err != nil {
		return v1.Descriptor{}, err
	}

	if len(notices) == 0 || fmt.Sprintf("%x", sha256.Sum256(notices)) != sums["THIRD-PARTY.md"] {
		return v1.Descriptor{}, errors.New("empty notices or checksum mismatch")
	}

	var config v1.ConfigFile

	config.Architecture, config.OS = arch, guestOS
	config.Config.Labels = map[string]string{noticesKey: string(notices)}
	config.RootFS.Type = "layers"

	var manifest v1.Manifest

	manifest.SchemaVersion, manifest.MediaType, manifest.Annotations = 2, types.OCIManifestSchema1, annotations(version)

	for i, filename := range []string{"kernel", "root.ext4"} {
		media, limit := kernelType, int64(maxKernel)
		if i == 1 {
			media, limit = rootType, maxRoot
		}

		desc, err := packLayer(ctx, filepath.Join(dir, filename), out, sums[filename], media, limit)
		if err != nil {
			return v1.Descriptor{}, err
		}

		manifest.Layers = append(manifest.Layers, desc)

		hash, err := v1.NewHash(desc.Annotations[rawSHA])
		if err != nil {
			return v1.Descriptor{}, fmt.Errorf("raw digest: %w", err)
		}

		config.RootFS.DiffIDs = append(config.RootFS.DiffIDs, hash)
	}

	manifest.Config, err = writeJSON(out, config, types.OCIConfigJSON)
	if err != nil {
		return v1.Descriptor{}, err
	}

	desc, err := writeJSON(out, manifest, types.OCIManifestSchema1)
	if err != nil {
		return v1.Descriptor{}, err
	}

	desc.Platform = new(v1.Platform)
	desc.Platform.OS, desc.Platform.Architecture = guestOS, arch
	desc.Annotations = annotations(version)

	return desc, nil
}

func checksums(dir string) (map[string]string, error) {
	data, err := readSmall(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return nil, err
	}

	sums := make(map[string]string)

	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 || !validHash("sha256:"+fields[0]) {
			return nil, errors.New("invalid SHA256SUMS line")
		}

		filename := strings.TrimPrefix(fields[1], "./")
		if _, exists := sums[filename]; exists {
			return nil, errors.New("duplicate SHA256SUMS path")
		}

		sums[filename] = fields[0]
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read checksums: %w", err)
	}

	return sums, nil
}

func readSmall(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open metadata: %w", err)
	}

	data, readErr := io.ReadAll(io.LimitReader(file, maxMetadata+1))
	if err := errors.Join(readErr, file.Close()); err != nil {
		return nil, fmt.Errorf("read metadata: %w", err)
	}

	if len(data) > maxMetadata {
		return nil, errors.New("metadata exceeds 1 MiB")
	}

	return data, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, fmt.Errorf("pack canceled: %w", err)
	}

	n, err := r.reader.Read(p)

	return n, err //nolint:wrapcheck // Preserve io.Reader's EOF contract.
}

func packLayer(ctx context.Context, path, out, want string, media types.MediaType, limit int64) (v1.Descriptor, error) {
	file, err := os.Open(path)
	if err != nil {
		return v1.Descriptor{}, fmt.Errorf("open payload: %w", err)
	}
	defer func() { _ = file.Close() }()

	temp, err := os.CreateTemp(filepath.Join(out, "blobs", "sha256"), ".pack-")
	if err != nil {
		return v1.Descriptor{}, fmt.Errorf("create blob: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()

	rawHash, blobHash := sha256.New(), sha256.New()
	writer := io.MultiWriter(temp, blobHash)

	var zipped *gzip.Writer
	if media == rootType {
		zipped = gzip.NewWriter(writer)
		writer = zipped
	}

	n, copyErr := io.Copy(writer, io.TeeReader(
		io.LimitReader(contextReader{ctx: ctx, reader: file}, limit+1), rawHash))

	var zipErr error
	if zipped != nil {
		zipErr = zipped.Close()
	}

	stat, statErr := temp.Stat()
	if err := errors.Join(copyErr, zipErr, statErr, temp.Close()); err != nil {
		return v1.Descriptor{}, fmt.Errorf("write payload: %w", err)
	}

	if n <= 0 || n > limit || fmt.Sprintf("%x", rawHash.Sum(nil)) != want {
		return v1.Descriptor{}, fmt.Errorf("invalid size or checksum for %s", path)
	}

	hash := v1.Hash{Algorithm: "sha256", Hex: fmt.Sprintf("%x", blobHash.Sum(nil))}
	if err := os.Rename(temp.Name(), filepath.Join(out, "blobs", "sha256", hash.Hex)); err != nil {
		return v1.Descriptor{}, fmt.Errorf("install blob: %w", err)
	}

	var desc v1.Descriptor

	desc.MediaType, desc.Digest, desc.Size = media, hash, stat.Size()
	desc.Annotations = map[string]string{rawSHA: "sha256:" + want, rawSize: strconv.FormatInt(n, 10)}

	return desc, nil
}

func writeJSON(out string, value any, media types.MediaType) (v1.Descriptor, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return v1.Descriptor{}, fmt.Errorf("encode artifact: %w", err)
	}

	if len(data) > maxMetadata {
		return v1.Descriptor{}, errors.New("encoded metadata exceeds 1 MiB")
	}

	hash := v1.Hash{Algorithm: "sha256", Hex: fmt.Sprintf("%x", sha256.Sum256(data))}
	if err := os.WriteFile(filepath.Join(out, "blobs", "sha256", hash.Hex), data, 0o600); err != nil {
		return v1.Descriptor{}, fmt.Errorf("write metadata blob: %w", err)
	}

	var desc v1.Descriptor

	desc.MediaType, desc.Digest, desc.Size = media, hash, int64(len(data))

	return desc, nil
}

// Resolve anonymously resolves and validates a production guest index.
func Resolve(ctx context.Context, repo, tagOrDigest, arch string) (Ref, error) {
	if repo != Repository {
		return Ref{}, errors.New("guest repository is not the compiled production repository")
	}

	return (client{repo: repo, transport: nil}).resolve(ctx, tagOrDigest, arch)
}

func (c client) options(ctx context.Context) []remote.Option {
	base := c.transport
	if base == nil {
		base = remote.DefaultTransport
	}
	// go-containerregistry defaults to anonymous unless the publisher adds a keychain.
	opts := []remote.Option{remote.WithContext(ctx), remote.WithTransport(manifestTransport{base: base})}

	return opts
}

type manifestTransport struct {
	base http.RoundTripper
}

func (t manifestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("guest registry request: %w", err)
	}

	if isManifestRequest(req) {
		response.Body = &manifestBody{ReadCloser: response.Body, remaining: maxMetadata + 1}
	}

	return response, nil
}

func isManifestRequest(req *http.Request) bool {
	for req.Response != nil && req.Response.Request != nil {
		req = req.Response.Request
	}

	path, ok := strings.CutPrefix(req.URL.Path, "/v2/")
	if !ok {
		return false
	}

	const operation = "/manifests/"

	position := strings.LastIndex(path, operation)
	if position <= 0 {
		return false
	}

	reference := path[position+len(operation):]

	return reference != "" && !strings.Contains(reference, "/")
}

type manifestBody struct {
	io.ReadCloser
	remaining int64
}

func (b *manifestBody) Read(data []byte) (int, error) {
	n, err := b.ReadCloser.Read(data[:min(int64(len(data)), b.remaining)])

	b.remaining -= int64(n)
	if b.remaining == 0 {
		return n, errors.New("manifest exceeds 1 MiB")
	}

	return n, err //nolint:wrapcheck // Preserve the reader EOF contract.
}

func (c client) reference(value string) (name.Reference, error) {
	suffix := ":" + value
	if strings.Contains(value, ":") {
		if !validHash(value) {
			return nil, errors.New("invalid canonical SHA-256 digest")
		}

		suffix = "@" + value
	}

	ref, err := name.ParseReference(c.repo+suffix, name.StrictValidation)
	if err != nil {
		return nil, fmt.Errorf("parse guest reference: %w", err)
	}

	return ref, nil
}

func (c client) resolve(ctx context.Context, value, arch string) (Ref, error) {
	ref, err := c.reference(value)
	if err != nil {
		return Ref{}, err
	}

	desc, err := remote.Get(ref, c.options(ctx)...)
	if err != nil {
		return Ref{}, fmt.Errorf("resolve guest: %w", err)
	}

	result, err := c.read(ctx, desc.Digest.String(), arch)
	if err != nil {
		return Ref{}, err
	}

	return result.ref, nil
}

func verifyMetadata(data []byte, desc v1.Descriptor) error {
	if len(data) > maxMetadata || int64(len(data)) != desc.Size ||
		fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != desc.Digest.String() {
		return errors.New("metadata digest or size mismatch")
	}

	return nil
}

func (c client) read(ctx context.Context, digest, arch string) (*artifact, error) {
	if !validHash(digest) {
		return nil, errors.New("invalid index digest")
	}

	ref, err := c.reference(digest)
	if err != nil {
		return nil, err
	}

	indexDesc, err := remote.Get(ref, c.options(ctx)...)
	if err != nil {
		return nil, fmt.Errorf("read pinned index: %w", err)
	}

	if indexDesc.Digest.String() != digest || indexDesc.MediaType != types.OCIImageIndex {
		return nil, errors.New("not the pinned OCI guest index")
	}

	if err := verifyMetadata(indexDesc.Manifest, indexDesc.Descriptor); err != nil {
		return nil, err
	}

	var index v1.IndexManifest
	if err := json.Unmarshal(indexDesc.Manifest, &index); err != nil {
		return nil, fmt.Errorf("decode index: %w", err)
	}

	child, err := selectChild(&index, arch)
	if err != nil {
		return nil, err
	}

	childRef, err := c.reference(child.Digest.String())
	if err != nil {
		return nil, err
	}

	childDesc, err := remote.Get(childRef, c.options(ctx)...)
	if err != nil {
		return nil, fmt.Errorf("read pinned child: %w", err)
	}

	if err := verifyMetadata(childDesc.Manifest, child); err != nil {
		return nil, err
	}

	var manifest v1.Manifest
	if err := json.Unmarshal(childDesc.Manifest, &manifest); err != nil {
		return nil, fmt.Errorf("decode child: %w", err)
	}

	if err := validate(&index, &manifest, arch); err != nil {
		return nil, err
	}

	image, err := childDesc.Image()
	if err != nil {
		return nil, fmt.Errorf("open guest image: %w", err)
	}

	configData, err := image.RawConfigFile()
	if err != nil {
		return nil, fmt.Errorf("read guest config: %w", err)
	}

	if err := verifyMetadata(configData, manifest.Config); err != nil {
		return nil, err
	}

	if err := validateConfig(configData, &manifest, arch); err != nil {
		return nil, err
	}

	return &artifact{
		ref:   Ref{Version: index.Annotations[versionKey], Compatibility: Compatibility, Digest: digest},
		index: &index, manifest: &manifest, image: image,
		indexData: indexDesc.Manifest, childData: childDesc.Manifest, configData: configData,
	}, nil
}

func validateConfig(configData []byte, manifest *v1.Manifest, arch string) error {
	var config v1.ConfigFile
	if err := json.Unmarshal(configData, &config); err != nil {
		return fmt.Errorf("decode guest config: %w", err)
	}

	if config.OS != guestOS || config.Architecture != arch ||
		config.Config.Labels[noticesKey] == "" || config.RootFS.Type != "layers" || len(config.RootFS.DiffIDs) != 2 {
		return errors.New("invalid guest config")
	}

	for i, layer := range manifest.Layers {
		if config.RootFS.DiffIDs[i].String() != layer.Annotations[rawSHA] {
			return errors.New("config raw digest mismatch")
		}
	}

	return nil
}

func descriptorValid(desc v1.Descriptor, media types.MediaType, limit int64) bool {
	return desc.MediaType == media && validHash(desc.Digest.String()) &&
		desc.Size > 0 && desc.Size <= limit && len(desc.URLs) == 0 && len(desc.Data) == 0
}

func selectChild(index *v1.IndexManifest, arch string) (v1.Descriptor, error) {
	if index.SchemaVersion != 2 || index.MediaType != types.OCIImageIndex ||
		len(index.Manifests) != 2 || !validVersion(index.Annotations[versionKey]) ||
		index.Annotations[compatKey] != strconv.Itoa(Compatibility) {
		return v1.Descriptor{}, errors.New("invalid guest index")
	}

	seen := make(map[string]bool)

	var selected v1.Descriptor

	for _, desc := range index.Manifests {
		if !descriptorValid(desc, types.OCIManifestSchema1, maxMetadata) ||
			desc.Platform == nil || desc.Platform.OS != guestOS ||
			(desc.Platform.Architecture != "amd64" && desc.Platform.Architecture != "arm64") ||
			desc.Platform.Variant != "" || seen[desc.Platform.Architecture] ||
			desc.Annotations[versionKey] != index.Annotations[versionKey] ||
			desc.Annotations[compatKey] != index.Annotations[compatKey] {
			return v1.Descriptor{}, errors.New("invalid guest child descriptor")
		}

		seen[desc.Platform.Architecture] = true
		if desc.Platform.Architecture == arch {
			selected = desc
		}
	}

	if selected.Platform == nil {
		return v1.Descriptor{}, fmt.Errorf("unsupported guest architecture %q", arch)
	}

	return selected, nil
}

func validate(index *v1.IndexManifest, manifest *v1.Manifest, arch string) error {
	if _, err := selectChild(index, arch); err != nil {
		return err
	}

	if manifest.SchemaVersion != 2 || manifest.MediaType != types.OCIManifestSchema1 ||
		manifest.Annotations[versionKey] != index.Annotations[versionKey] ||
		manifest.Annotations[compatKey] != index.Annotations[compatKey] ||
		!descriptorValid(manifest.Config, types.OCIConfigJSON, maxMetadata) || len(manifest.Layers) != 2 {
		return errors.New("invalid guest manifest")
	}

	for i, desc := range manifest.Layers {
		media, limit := kernelType, int64(maxKernel)
		if i == 1 {
			media, limit = rootType, maxRoot
		}

		size, err := strconv.ParseInt(desc.Annotations[rawSize], 10, 64)
		if !descriptorValid(desc, media, limit+(limit/100)+1024) ||
			!validHash(desc.Annotations[rawSHA]) || err != nil || size <= 0 || size > limit ||
			strconv.FormatInt(size, 10) != desc.Annotations[rawSize] {
			return errors.New("invalid guest layer descriptor")
		}

		if i == 0 && (size != desc.Size || desc.Annotations[rawSHA] != desc.Digest.String()) {
			return errors.New("identity kernel descriptor mismatch")
		}
	}

	return nil
}

// Push copies the staged guest index to the production repository without conversion.
// Only this publisher operation consults the user's registry credentials.
func Push(ctx context.Context, dir, ref string) error {
	tag, err := name.NewTag(ref, name.StrictValidation)
	if err != nil {
		return fmt.Errorf("parse publisher reference: %w", err)
	}

	if tag.Context().Name() != Repository {
		return errors.New("publisher requires the production repository")
	}

	return (client{repo: Repository, transport: nil}).push(ctx, dir, tag.TagStr(), authn.DefaultKeychain)
}

func (c client) push(ctx context.Context, dir, tag string, keychain authn.Keychain) error {
	path, err := layout.FromPath(dir)
	if err != nil {
		return fmt.Errorf("open layout: %w", err)
	}

	top, err := path.ImageIndex()
	if err != nil {
		return fmt.Errorf("read layout index: %w", err)
	}

	manifest, err := top.IndexManifest()
	if err != nil {
		return fmt.Errorf("read layout manifest: %w", err)
	}

	if len(manifest.Manifests) != 1 {
		return errors.New("layout must contain one image or index")
	}

	digest := manifest.Manifests[0].Digest

	ref, err := name.NewTag(c.repo+":"+tag, name.StrictValidation)
	if err != nil {
		return fmt.Errorf("parse publisher tag: %w", err)
	}

	opts := c.options(ctx)
	opts = append(opts, remote.WithAuthFromKeychain(keychain))

	switch manifest.Manifests[0].MediaType { //nolint:exhaustive // Only OCI images and indexes are publishable.
	case types.OCIImageIndex:
		index, err := top.ImageIndex(digest)
		if err != nil {
			return fmt.Errorf("open guest index: %w", err)
		}

		if err := remote.WriteIndex(ref, index, opts...); err != nil {
			return fmt.Errorf("push guest index: %w", err)
		}
	case types.OCIManifestSchema1:
		image, err := top.Image(digest)
		if err != nil {
			return fmt.Errorf("open source image: %w", err)
		}

		if err := remote.Write(ref, image, opts...); err != nil {
			return fmt.Errorf("push source image: %w", err)
		}
	default:
		return errors.New("unsupported layout media type")
	}

	got, err := remote.Get(ref, opts...)
	if err != nil {
		return fmt.Errorf("verify published digest: %w", err)
	}

	if got.Digest != digest {
		return errors.New("published guest index digest changed")
	}

	return nil
}
