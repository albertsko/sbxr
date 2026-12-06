package guestdist

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"golang.org/x/mod/semver"
	"golang.org/x/sys/unix"
)

// Store shares a per-user cache and durable selection between CLI and daemon.
// Cache and State are the corresponding paths.Dirs directories, not guest subdirectories.
type Store struct {
	Cache  string
	State  string
	client client
}

// NewStore uses only the compiled production repository and native guest architecture.
func NewStore(cache, state string) *Store {
	return &Store{Cache: cache, State: state, client: client{repo: Repository, transport: nil}}
}

func validRef(ref Ref) bool {
	return validVersion(ref.Version) && validHash(ref.Digest) && ref.Compatibility > 0
}

// Current selects offline without changing durable state or fetching any bytes.
// Ordering uses digest-verified durable index bytes, never evictable cache metadata.
func (s *Store) Current(builtin Ref) (Ref, error) {
	if !validRef(builtin) || builtin.Compatibility != Compatibility {
		return Ref{}, errors.New("invalid built-in guest identity")
	}

	selected, err := s.selection(builtin)
	if err != nil {
		return Ref{}, err
	}

	if selected == builtin {
		return builtin, nil
	}

	if err := s.verifySelection(selected); err != nil {
		return Ref{}, err
	}

	if selected.Compatibility != builtin.Compatibility {
		return builtin, nil
	}

	if semver.Compare(selected.Version, builtin.Version) > 0 {
		return selected, nil
	}

	return builtin, nil
}

func (s *Store) selectionIndex(digest string) string {
	return filepath.Join(s.State, "guest-index-"+digest[7:]+".json")
}

func (s *Store) verifySelection(ref Ref) error {
	data, err := readSmall(s.selectionIndex(ref.Digest))
	if err != nil {
		return fmt.Errorf("read durable guest index (restore state or remove guest-selection.json): %w", err)
	}

	if fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != ref.Digest {
		return errors.New("durable guest index digest mismatch")
	}

	var index v1.IndexManifest
	if err := json.Unmarshal(data, &index); err != nil {
		return fmt.Errorf("decode durable guest index: %w", err)
	}

	if index.Annotations[versionKey] != ref.Version || index.Annotations[compatKey] != strconv.Itoa(ref.Compatibility) {
		return errors.New("selected identity does not match durable guest index")
	}

	return nil
}

func (s *Store) selection(builtin Ref) (Ref, error) {
	path := filepath.Join(s.State, "guest-selection.json")

	data, err := readSmall(path)
	if errors.Is(err, os.ErrNotExist) {
		return builtin, nil
	}

	if err != nil {
		return Ref{}, fmt.Errorf("read guest selection: %w", err)
	}

	var selected Ref

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&selected); err != nil || !validRef(selected) {
		return Ref{}, fmt.Errorf("malformed guest selection; remove %s and retry", path)
	}

	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Ref{}, fmt.Errorf("malformed guest selection; remove %s and retry", path)
	}

	return selected, nil
}

// Ensure verifies both payloads before returning boot paths. It never writes selection.
func (s *Store) Ensure(ctx context.Context, ref Ref) (payload Payload, err error) {
	lock, err := s.lock(ctx)
	if err != nil {
		return Payload{}, err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()

	return s.ensure(ctx, ref)
}

// Upgrade resolves the fixed compatibility tag, then compares and installs under the per-user lock.
func (s *Store) Upgrade(ctx context.Context, builtin Ref) (ref Ref, changed bool, err error) {
	candidate, err := s.client.resolve(ctx, UpgradeTag, runtime.GOARCH)
	if err != nil {
		return Ref{}, false, err
	}

	if candidate.Compatibility != builtin.Compatibility {
		return Ref{}, false, errors.New("upgrade candidate has incompatible guest contract")
	}

	lock, err := s.lock(ctx)
	if err != nil {
		return Ref{}, false, err
	}

	defer func() { err = errors.Join(err, lock.Close()) }()

	current, err := s.Current(builtin)
	if err != nil {
		return Ref{}, false, err
	}

	if semver.Compare(candidate.Version, current.Version) <= 0 {
		return current, false, nil
	}

	if _, err := s.ensure(ctx, candidate); err != nil {
		return Ref{}, false, err
	}

	a, err := s.cached(candidate)
	if err != nil {
		return Ref{}, false, err
	}
	// Install digest-keyed ordering evidence before publishing the selection that references it.
	if err := atomicFile(s.selectionIndex(candidate.Digest), func(file *os.File) error {
		_, err := io.Copy(file, contextReader{ctx: ctx, reader: bytes.NewReader(a.indexData)})
		if err != nil {
			return fmt.Errorf("write durable guest index: %w", err)
		}

		return nil
	}); err != nil {
		return Ref{}, false, err
	}

	data, err := json.Marshal(candidate)
	if err != nil {
		return Ref{}, false, fmt.Errorf("encode guest selection: %w", err)
	}

	if err := atomicFile(filepath.Join(s.State, "guest-selection.json"), func(file *os.File) error {
		_, err := io.Copy(file, contextReader{ctx: ctx, reader: bytes.NewReader(data)})
		if err != nil {
			return fmt.Errorf("write selection: %w", err)
		}

		return nil
	}); err != nil {
		return Ref{}, false, err
	}

	return candidate, true, nil
}

func (s *Store) lock(ctx context.Context) (*os.File, error) {
	if !filepath.IsAbs(s.Cache) || !filepath.IsAbs(s.State) {
		return nil, errors.New("guest cache and state paths must be absolute")
	}

	if err := os.MkdirAll(s.State, 0o700); err != nil {
		return nil, fmt.Errorf("create guest state: %w", err)
	}

	file, err := os.OpenFile(filepath.Join(s.State, "guest.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open guest lock: %w", err)
	}

	for {
		if err := ctx.Err(); err != nil {
			return nil, errors.Join(err, file.Close())
		}

		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return file, nil // Closing the descriptor releases the advisory lock.
		}

		if !errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errors.Join(fmt.Errorf("lock guest store: %w", err), file.Close())
		}

		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), file.Close())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (s *Store) ensure(ctx context.Context, ref Ref) (Payload, error) {
	if !validRef(ref) || ref.Compatibility != Compatibility {
		return Payload{}, errors.New("invalid or incompatible guest identity")
	}

	a, err := s.cached(ref)
	if err != nil {
		a, err = s.client.read(ctx, ref.Digest, runtime.GOARCH)
		if err != nil {
			return Payload{}, fmt.Errorf(
				"guest %s missing verified cache bytes (network required): %w",
				ref.Digest,
				err,
			)
		}

		if a.ref != ref {
			return Payload{}, errors.New("guest identity does not match pinned metadata")
		}

		if err := s.saveMetadata(a); err != nil {
			return Payload{}, err
		}
	}

	var paths [2]string

	for i, desc := range a.manifest.Layers {
		path := filepath.Join(s.Cache, "guest", "blobs", desc.Annotations[rawSHA][7:])

		paths[i] = path
		if err := verifyFile(ctx, path, desc); err == nil {
			continue
		}

		if a.image == nil {
			a, err = s.client.read(ctx, ref.Digest, runtime.GOARCH)
			if err != nil {
				return Payload{}, fmt.Errorf("guest payload missing or damaged (network required): %w", err)
			}

			if a.ref != ref {
				return Payload{}, errors.New("guest identity does not match pinned metadata")
			}
		}

		layer, err := a.image.LayerByDigest(desc.Digest)
		if err != nil {
			return Payload{}, fmt.Errorf("open guest layer: %w", err)
		}

		stream, err := layer.Compressed()
		if err != nil {
			return Payload{}, fmt.Errorf("fetch guest layer: %w", err)
		}

		if err := installBlob(ctx, path, stream, desc); err != nil {
			return Payload{}, err
		}
	}

	return Payload{Kernel: paths[0], Root: paths[1]}, nil
}

func (s *Store) metadataDir(digest string) string {
	return filepath.Join(s.Cache, "guest", "index", digest[7:])
}

func (s *Store) saveMetadata(a *artifact) error {
	dir := s.metadataDir(a.ref.Digest)

	files := map[string][]byte{
		"index": a.indexData, runtime.GOARCH: a.childData, runtime.GOARCH + "-config": a.configData,
	}
	for name, data := range files {
		if err := atomicFile(filepath.Join(dir, name), func(file *os.File) error {
			_, err := file.Write(data)
			if err != nil {
				return fmt.Errorf("write metadata: %w", err)
			}

			return nil
		}); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) cached(ref Ref) (*artifact, error) {
	dir := s.metadataDir(ref.Digest)

	indexData, err := readSmall(filepath.Join(dir, "index"))
	if err != nil {
		return nil, fmt.Errorf("read cached index: %w", err)
	}

	if fmt.Sprintf("sha256:%x", sha256.Sum256(indexData)) != ref.Digest {
		return nil, errors.New("cached index digest mismatch")
	}

	var index v1.IndexManifest
	if err := json.Unmarshal(indexData, &index); err != nil {
		return nil, fmt.Errorf("decode cached index: %w", err)
	}

	child, err := selectChild(&index, runtime.GOARCH)
	if err != nil {
		return nil, err
	}

	if index.Annotations[versionKey] != ref.Version || index.Annotations[compatKey] != strconv.Itoa(ref.Compatibility) {
		return nil, errors.New("selected identity does not match cached index")
	}

	childData, err := readSmall(filepath.Join(dir, runtime.GOARCH))
	if err != nil {
		return nil, fmt.Errorf("read cached child: %w", err)
	}

	if err := verifyMetadata(childData, child); err != nil {
		return nil, err
	}

	var manifest v1.Manifest
	if err := json.Unmarshal(childData, &manifest); err != nil {
		return nil, fmt.Errorf("decode cached child: %w", err)
	}

	if err := validate(&index, &manifest, runtime.GOARCH); err != nil {
		return nil, err
	}

	configData, err := readSmall(filepath.Join(dir, runtime.GOARCH+"-config"))
	if err != nil {
		return nil, fmt.Errorf("read cached config: %w", err)
	}

	if err := verifyMetadata(configData, manifest.Config); err != nil {
		return nil, err
	}

	if err := validateConfig(configData, &manifest, runtime.GOARCH); err != nil {
		return nil, err
	}

	return &artifact{
		ref: ref, index: &index, manifest: &manifest, image: nil,
		indexData: indexData, childData: childData, configData: configData,
	}, nil
}

func verifyFile(ctx context.Context, path string, desc v1.Descriptor) (err error) {
	size, err := strconv.ParseInt(desc.Annotations[rawSize], 10, 64)
	if err != nil {
		return fmt.Errorf("parse raw size: %w", err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect cached blob: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() != size {
		return errors.New("cached blob is not a regular file of expected size")
	}

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open cached blob: %w", err)
	}

	defer func() { err = errors.Join(err, file.Close()) }()

	hash := sha256.New()

	n, err := io.Copy(hash, io.LimitReader(contextReader{ctx: ctx, reader: file}, size+1))
	if err != nil {
		return fmt.Errorf("hash cached blob: %w", err)
	}

	if n != size || fmt.Sprintf("sha256:%x", hash.Sum(nil)) != desc.Annotations[rawSHA] {
		return errors.New("cached blob hash mismatch")
	}

	return nil
}

func installBlob(ctx context.Context, path string, stream io.ReadCloser, desc v1.Descriptor) (err error) {
	closed := false
	defer func() {
		if !closed {
			err = errors.Join(err, stream.Close())
		}
	}()

	size, err := strconv.ParseInt(desc.Annotations[rawSize], 10, 64)

	limit := int64(maxKernel)
	if desc.MediaType == rootType {
		limit = maxRoot
	}

	if err != nil || size <= 0 || size > limit || desc.Size <= 0 || desc.Size > limit+limit/100+1024 {
		return errors.New("guest payload size exceeds role limit")
	}

	return atomicFile(path, func(file *os.File) (err error) {
		compressedHash := sha256.New()
		compressed := &io.LimitedReader{R: contextReader{ctx: ctx, reader: stream}, N: desc.Size + 1}
		reader := io.TeeReader(compressed, compressedHash)

		raw := reader

		if desc.MediaType == rootType {
			var z *gzip.Reader

			z, err = gzip.NewReader(reader)
			if err != nil {
				return fmt.Errorf("decode guest gzip: %w", err)
			}
			defer func() { err = errors.Join(err, z.Close()) }()

			raw = z
		}

		rawHash := sha256.New()

		n, err := io.Copy(io.MultiWriter(file, rawHash), io.LimitReader(raw, size+1))
		if err != nil {
			return fmt.Errorf("decode guest payload: %w", err)
		}

		if n != size || fmt.Sprintf("sha256:%x", rawHash.Sum(nil)) != desc.Annotations[rawSHA] {
			return errors.New("raw guest payload size or digest mismatch")
		}
		// Drain all compressed bytes, including bytes buffered beyond the final gzip member.
		if _, err := io.Copy(io.Discard, reader); err != nil {
			return fmt.Errorf("finish compressed guest stream: %w", err)
		}

		if compressed.N != 1 || fmt.Sprintf("sha256:%x", compressedHash.Sum(nil)) != desc.Digest.String() {
			return errors.New("compressed guest payload size or digest mismatch")
		}

		closed = true

		if err := stream.Close(); err != nil {
			return fmt.Errorf("close guest stream: %w", err)
		}

		return nil
	})
}

func atomicFile(path string, write func(*os.File) error) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create guest directory: %w", err)
	}

	file, err := os.CreateTemp(dir, ".partial-")
	if err != nil {
		return fmt.Errorf("create guest temporary file: %w", err)
	}

	defer func() {
		removeErr := os.Remove(file.Name())
		if !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()

	writeErr := write(file)
	syncErr := file.Sync()

	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return fmt.Errorf("write guest file: %w", err)
	}

	if err := os.Rename(file.Name(), path); err != nil {
		return fmt.Errorf("install guest file: %w", err)
	}

	parent, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open guest directory: %w", err)
	}

	return errors.Join(parent.Sync(), parent.Close())
}
