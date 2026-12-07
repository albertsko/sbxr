// Package install applies verified OCI layers to an offline guest filesystem.
package install

import (
	"archive/tar"
	"bytes"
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
		beforeNext, err := scratch.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, fmt.Errorf("locate tar record: %w", err)
		}

		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			if err := validateTarEnd(scratch, beforeNext); err != nil {
				return nil, err
			}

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

func validateTarEnd(scratch *os.File, beforeNext int64) error {
	end, err := scratch.Seek(0, io.SeekCurrent)
	if err != nil {
		return fmt.Errorf("locate tar end: %w", err)
	}

	info, err := scratch.Stat()
	if err != nil {
		return fmt.Errorf("stat tar: %w", err)
	}

	// EOF must consume only padding and two physical end blocks, never a dangling extension.
	if end != (beforeNext+511)/512*512+1024 || info.Size()%512 != 0 {
		return errors.New("truncated tar padding or end blocks")
	}

	var block, zero [512]byte
	for offset := end - 1024; offset < info.Size(); offset += 512 {
		if _, err := scratch.ReadAt(block[:], offset); err != nil {
			return fmt.Errorf("read tar end blocks: %w", err)
		}

		if !bytes.Equal(block[:], zero[:]) {
			return errors.New("nonzero tar end block or trailing data")
		}
	}

	return nil
}

func whiteout(root *os.Root, name string) (result error) {
	dir, base := path.Dir(name), path.Base(name)

	parent, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("open whiteout root: %w", err)
	}

	defer func() { result = errors.Join(result, parent.Close()) }()
	// Walk each lower component without following links, including intermediate parents.
	for component := range strings.SplitSeq(dir, "/") {
		if component == "." {
			continue
		}

		next, err := unix.Openat(
			int(parent.Fd()),
			component,
			unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC,
			0,
		)
		if errors.Is(err, unix.ENOENT) {
			return nil
		}

		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			if err := unix.Unlinkat(int(parent.Fd()), component, 0); err != nil {
				return fmt.Errorf("remove lower nondirectory: %w", err)
			}

			return nil
		}

		if err != nil {
			return fmt.Errorf("open lower directory: %w", err)
		}

		previous := parent
		parent = os.NewFile(uintptr(next), component)

		if err := previous.Close(); err != nil {
			return fmt.Errorf("close lower parent: %w", err)
		}
	}

	confined, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", parent.Fd()))
	if err != nil {
		return fmt.Errorf("open confined whiteout parent: %w", err)
	}

	defer func() { result = errors.Join(result, confined.Close()) }()

	if base != ".wh..wh..opq" {
		if err := confined.RemoveAll(strings.TrimPrefix(base, ".wh.")); err != nil {
			return fmt.Errorf("remove whiteout target: %w", err)
		}

		return nil
	}

	children, err := parent.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("read opaque directory: %w", err)
	}

	for _, child := range children {
		if err := confined.RemoveAll(child.Name()); err != nil {
			return fmt.Errorf("remove opaque child: %w", err)
		}
	}

	return nil
}

func extract(root *os.Root, reader *tar.Reader) error {
	deferred := deferredEntries{
		directories: map[string]*tar.Header{}, pending: map[string]*tar.Header{},
		waiting: map[string]map[string]*tar.Header{}, descendants: map[string]int{},
	}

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

		deferred.remove(name)

		if err := root.MkdirAll(path.Dir(name), 0o700); err != nil {
			return fmt.Errorf("create parent: %w", err)
		}

		if header.Typeflag == tar.TypeDir {
			if err := makeDirectory(root, name); err != nil {
				return err
			}

			deferred.directories[name] = header
			deferred.countParents(name, 1)
		} else {
			if err := root.RemoveAll(name); err != nil {
				return fmt.Errorf("replace entry: %w", err)
			}

			deferred.discardDescendants(name)

			if err := deferred.extractEntry(root, header, reader); err != nil {
				return err
			}
		}

		if err := deferred.resolveAvailable(root); err != nil {
			return err
		}
	}

	if len(deferred.pending) != 0 {
		return errors.New("unresolved or cyclic layer hard links")
	}

	return finalizeDirectories(root, deferred.directories)
}

func finalizeDirectories(root *os.Root, directories map[string]*tar.Header) error {
	names := make([]string, 0, len(directories))
	for name := range directories {
		names = append(names, name)
	}

	sortDirectoryNames(names)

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

func sortDirectoryNames(names []string) {
	slices.SortFunc(names, func(a, b string) int {
		if a == b {
			return 0
		}

		if a == "." {
			return 1
		}

		if b == "." {
			return -1
		}

		if depth := strings.Count(b, "/") - strings.Count(a, "/"); depth != 0 {
			return depth
		}

		return strings.Compare(a, b)
	})
}

// deferredEntries indexes forward links by target and counts tracked descendants by ancestor.
// New regular files have no tracked descendants and never scan deferred entries.
type deferredEntries struct {
	directories map[string]*tar.Header
	pending     map[string]*tar.Header
	waiting     map[string]map[string]*tar.Header
	descendants map[string]int
}

func (d *deferredEntries) countParents(name string, delta int) {
	if name == "." {
		return
	}

	for parent := path.Dir(name); ; parent = path.Dir(parent) {
		d.descendants[parent] += delta
		if d.descendants[parent] == 0 {
			delete(d.descendants, parent)
		}

		if parent == "." {
			return
		}
	}
}

func (d *deferredEntries) remove(name string) {
	if _, ok := d.directories[name]; ok {
		delete(d.directories, name)
		d.countParents(name, -1)
	}

	if header, ok := d.pending[name]; ok {
		delete(d.pending, name)
		delete(d.waiting[header.Linkname], name)

		if len(d.waiting[header.Linkname]) == 0 {
			delete(d.waiting, header.Linkname)
		}

		d.countParents(name, -1)
	}
}

func (d *deferredEntries) discardDescendants(name string) {
	if d.descendants[name] == 0 {
		return
	}

	for key := range d.directories {
		if strings.HasPrefix(key, name+"/") {
			d.remove(key)
		}
	}

	for key := range d.pending {
		if strings.HasPrefix(key, name+"/") {
			d.remove(key)
		}
	}
}

func (d *deferredEntries) addLink(header *tar.Header) {
	d.pending[header.Name] = header
	if d.waiting[header.Linkname] == nil {
		d.waiting[header.Linkname] = map[string]*tar.Header{}
	}

	d.waiting[header.Linkname][header.Name] = header
	d.countParents(header.Name, 1)
}

func (d *deferredEntries) resolve(root *os.Root, ready string) error {
	queue := []string{ready}
	for len(queue) > 0 {
		target := queue[0]
		queue = queue[1:]

		for name := range d.waiting[target] {
			if err := root.Link(target, name); err != nil {
				return fmt.Errorf("create hard link: %w", err)
			}

			d.remove(name)
			queue = append(queue, name)
		}
	}

	return nil
}

func (d *deferredEntries) extractEntry(root *os.Root, header *tar.Header, reader io.Reader) error {
	ready := header.Name
	if header.Typeflag == tar.TypeLink {
		target, err := cleanName(header.Linkname)
		if err != nil {
			return err
		}

		header.Linkname = target
		d.addLink(header)

		ready = header.Linkname
		if _, err := root.Lstat(ready); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return fmt.Errorf("stat hard link target: %w", err)
		}
	} else if err := createEntry(root, header, reader); err != nil {
		return err
	}

	return d.resolve(root, ready)
}

// resolveAvailable binds aliases at first reachability, before later entries can change their parents.
// This lookup runs after each entry only while forward links remain; literal matches use resolve first.
func (d *deferredEntries) resolveAvailable(root *os.Root) error {
	for len(d.pending) > 0 {
		before := len(d.pending)
		for target := range d.waiting {
			// A missing entry, a non-directory parent or a symlink loop can still change later.
			if _, err := root.Lstat(target); notReachableYet(err) {
				continue
			} else if err != nil {
				return fmt.Errorf("stat remaining hardlink target: %w", err)
			}

			if err := d.resolve(root, target); err != nil {
				return err
			}
		}

		if len(d.pending) == before {
			return nil
		}
	}

	return nil
}

func notReachableYet(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP)
}
