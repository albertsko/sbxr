// Package install applies verified OCI layers to an offline guest filesystem.
package install

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

// Apply verifies the complete layer before mutating root, then applies its lower-tree whiteouts and entries.
// The caller must exclusively own the offline root on ext4 until installation finishes.
func Apply(root string, layer proto.Layer, src io.Reader) (result error) {
	tree, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open image root: %w", err)
	}
	defer func() { result = errors.Join(result, tree.Close()) }()

	directory, err := tree.Open(".")
	if err != nil {
		return fmt.Errorf("open scratch directory: %w", err)
	}

	defer func() { result = errors.Join(result, directory.Close()) }()

	fd, err := unix.Openat(int(directory.Fd()), ".", unix.O_TMPFILE|unix.O_RDWR|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("create unlinked layer scratch: %w", err)
	}

	scratch := os.NewFile(uintptr(fd), "layer scratch")
	defer func() { result = errors.Join(result, scratch.Close()) }()

	if err := unpack(scratch, layer, src); err != nil {
		return err
	}

	whiteouts, err := scan(scratch)
	if err != nil {
		return err
	}

	for _, name := range whiteouts {
		if err := whiteout(tree, name); err != nil {
			return fmt.Errorf("whiteout %s: %w", name, err)
		}
	}

	if _, err := scratch.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind layer: %w", err)
	}

	if err := extract(tree, tar.NewReader(scratch)); err != nil {
		return fmt.Errorf("extract layer: %w", err)
	}

	return nil
}

func unpack(dst *os.File, layer proto.Layer, src io.Reader) error {
	if layer.Size < 0 || layer.Size == int64(^uint64(0)>>1) {
		return errors.New("invalid layer size")
	}

	compressedHash := sha256.New()
	limited := &io.LimitedReader{R: src, N: layer.Size + 1}
	compressed := io.TeeReader(limited, compressedHash)

	uncompressed := compressed

	switch layer.MediaType {
	case "application/vnd.oci.image.layer.v1.tar", "application/vnd.docker.image.rootfs.diff.tar":
	case "application/vnd.oci.image.layer.v1.tar+gzip", "application/vnd.docker.image.rootfs.diff.tar.gzip":
		reader, err := gzip.NewReader(compressed)
		if err != nil {
			return fmt.Errorf("open gzip: %w", err)
		}
		defer func() { _ = reader.Close() }()

		uncompressed = reader
	case "application/vnd.oci.image.layer.v1.tar+zstd":
		reader, err := zstd.NewReader(compressed, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return fmt.Errorf("open zstd: %w", err)
		}
		defer reader.Close()

		uncompressed = reader
	default:
		return fmt.Errorf("unsupported layer media type %q", layer.MediaType)
	}

	diffHash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(dst, diffHash), uncompressed); err != nil {
		return fmt.Errorf("decompress layer: %w", err)
	}

	if _, err := io.Copy(io.Discard, compressed); err != nil {
		return fmt.Errorf("finish compressed layer: %w", err)
	}

	if limited.N != 1 || fmt.Sprintf("sha256:%x", compressedHash.Sum(nil)) != layer.Digest {
		return errors.New("compressed layer size or digest mismatch")
	}

	if fmt.Sprintf("sha256:%x", diffHash.Sum(nil)) != layer.DiffID {
		return errors.New("layer DiffID mismatch")
	}

	if _, err := dst.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind verified layer: %w", err)
	}

	return nil
}

func cleanName(name string) (string, error) {
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsRune(name, 0) ||
		slices.Contains(strings.Split(name, "/"), "..") {
		return "", fmt.Errorf("escaping layer name %q", name)
	}

	return path.Clean(name), nil
}

func scan(scratch *os.File) ([]string, error) {
	var whiteouts []string

	reader := tar.NewReader(scratch)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return whiteouts, nil
		}

		if err != nil {
			return nil, fmt.Errorf("validate layer tar: %w", err)
		}

		name, err := cleanName(header.Name)
		if err != nil {
			return nil, err
		}

		if header.Typeflag == tar.TypeLink {
			if _, err := cleanName(header.Linkname); err != nil {
				return nil, err
			}
		}

		if name == "." && header.Typeflag != tar.TypeDir {
			return nil, errors.New("root entry is not a directory")
		}

		switch header.Typeflag {
		case tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeLink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		default:
			return nil, fmt.Errorf("unsupported tar type %d", header.Typeflag)
		}

		if strings.HasPrefix(path.Base(name), ".wh.") {
			if header.Typeflag != tar.TypeReg || header.Size != 0 ||
				slices.Contains([]string{".wh.", ".wh..", ".wh..."}, path.Base(name)) {
				return nil, fmt.Errorf("invalid whiteout %q", name)
			}

			whiteouts = append(whiteouts, name)
		}

		//nolint:gosec // This reader is an already decompressed, disk-backed tar.
		if _, err := io.Copy(io.Discard, reader); err != nil {
			return nil, fmt.Errorf("validate tar payload: %w", err)
		}
	}
}

func whiteout(root *os.Root, name string) (result error) {
	dir, base := path.Dir(name), path.Base(name)
	if base != ".wh..wh..opq" {
		if err := root.RemoveAll(path.Join(dir, strings.TrimPrefix(base, ".wh."))); err != nil {
			return fmt.Errorf("remove whiteout target: %w", err)
		}

		return nil
	}

	file, err := root.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if errors.Is(err, unix.ENOTDIR) {
		if err := root.RemoveAll(dir); err != nil {
			return fmt.Errorf("replace opaque directory: %w", err)
		}

		return nil
	}

	if err != nil {
		return fmt.Errorf("open opaque directory: %w", err)
	}

	defer func() { result = errors.Join(result, file.Close()) }()

	children, err := file.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("read opaque directory: %w", err)
	}

	for _, child := range children {
		if err := root.RemoveAll(path.Join(dir, child.Name())); err != nil {
			return fmt.Errorf("remove opaque child: %w", err)
		}
	}

	return nil
}

func extract(root *os.Root, reader *tar.Reader) error {
	directories := map[string]*tar.Header{}
	pending := map[string]*tar.Header{}

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}

		name, err := cleanName(header.Name)
		if err != nil {
			return err
		}

		if strings.HasPrefix(path.Base(name), ".wh.") {
			continue
		}

		header.Name = name
		delete(pending, name)
		delete(directories, name)

		if err := root.MkdirAll(path.Dir(name), 0o700); err != nil {
			return fmt.Errorf("create parent: %w", err)
		}

		if header.Typeflag == tar.TypeDir {
			if err := makeDirectory(root, name); err != nil {
				return err
			}

			directories[name] = header

			continue
		}

		if err := root.RemoveAll(name); err != nil {
			return fmt.Errorf("replace entry: %w", err)
		}

		discardDescendants(directories, name)
		discardDescendants(pending, name)

		if header.Typeflag == tar.TypeLink {
			pending[name] = header
		} else if err := createEntry(root, header, reader); err != nil {
			return err
		}

		if err := linkPending(root, pending); err != nil {
			return err
		}
	}

	if len(pending) != 0 {
		return errors.New("unresolved or cyclic layer hard links")
	}

	return finalizeDirectories(root, directories)
}

func finalizeDirectories(root *os.Root, directories map[string]*tar.Header) error {
	names := make([]string, 0, len(directories))
	for name := range directories {
		names = append(names, name)
	}

	slices.SortFunc(names, func(a, b string) int { return strings.Count(b, "/") - strings.Count(a, "/") })

	for _, name := range names {
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			return fmt.Errorf("stat final directory: %w", err)
		}

		if info.IsDir() {
			if err := metadata(root, directories[name]); err != nil {
				return err
			}
		}
	}

	return nil
}

func makeDirectory(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err == nil && info.IsDir() {
		return nil
	}

	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat directory: %w", err)
	}

	if err := root.RemoveAll(name); err != nil {
		return fmt.Errorf("replace directory: %w", err)
	}

	if err := root.Mkdir(name, 0o700); err != nil {
		return fmt.Errorf("create directory: %w", err)
	}

	return nil
}

func linkPending(root *os.Root, pending map[string]*tar.Header) error {
	for {
		progress := false

		for name, header := range pending {
			if _, err := root.Lstat(header.Linkname); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return fmt.Errorf("stat hard link: %w", err)
			}

			if err := root.Link(header.Linkname, name); err != nil {
				return fmt.Errorf("create hard link: %w", err)
			}

			delete(pending, name)

			progress = true
		}

		if !progress {
			return nil
		}
	}
}

func createEntry(root *os.Root, header *tar.Header, src io.Reader) error {
	switch header.Typeflag {
	case tar.TypeReg:
		file, err := root.OpenFile(header.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("create file: %w", err)
		}

		_, copyErr := io.Copy(file, src)
		if err := errors.Join(copyErr, file.Close()); err != nil {
			return fmt.Errorf("write file: %w", err)
		}
	case tar.TypeSymlink:
		if err := root.Symlink(header.Linkname, header.Name); err != nil {
			return fmt.Errorf("create symlink: %w", err)
		}
	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		if err := makeDevice(root, header); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unexpected tar type %d", header.Typeflag)
	}

	return metadata(root, header)
}

func discardDescendants(entries map[string]*tar.Header, name string) {
	for key := range entries {
		if strings.HasPrefix(key, name+"/") {
			delete(entries, key)
		}
	}
}
