// Package disk builds an offline ext4 disk from verified OCI layers.
package disk

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
)

type node struct {
	children map[string]*node
	blob     string
	target   string
	mode     int64
	uid, gid int
	mtime    int64
	attrs    map[string]string
	links    int
	written  int
}

func directory() *node {
	n := &node{}
	n.children = make(map[string]*node)
	n.mode = 0o40755

	return n
}

type builder struct {
	root         *node
	work         *os.Root
	bytesLeft    int64
	streamLeft   int64
	entriesLeft  int
	metadataLeft int
	serial       int
}

// Host filenames are generated numbers, never guest names or link targets.
func (b *builder) save(r io.Reader, size int64) (string, error) {
	if size < 0 || size > b.bytesLeft {
		return "", errors.New("expanded layers exceed disk budget")
	}

	b.bytesLeft -= size
	b.serial++
	name := strconv.Itoa(b.serial)

	f, err := b.work.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("stage file: %w", err)
	}

	_, err = io.CopyN(f, r, size)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", fmt.Errorf("write staged file: %w", err)
	}

	return name, nil
}

// Inside quotes debugfs treats backslashes literally, even before the closing quote.
func literal(s string) bool {
	return s != "" && !strings.ContainsAny(s, "\"\r\n\x00")
}

func clean(s string) (string, error) {
	if len(s) >= 4096 || !literal(s) || path.IsAbs(s) || strings.Contains("/"+s+"/", "/../") {
		return "", fmt.Errorf("unsafe or unsupported guest path %q", s)
	}

	for part := range strings.SplitSeq(s, "/") {
		if len(part) > 255 {
			return "", fmt.Errorf("guest path component exceeds 255 bytes: %q", part)
		}
	}

	return path.Clean(s), nil
}

func (b *builder) entry(h *tar.Header, r io.Reader) (*node, error) {
	if h.Uid < 0 || h.Gid < 0 || h.Uid > math.MaxUint32 || h.Gid > math.MaxUint32 {
		return nil, errors.New("invalid guest ownership")
	}

	n := &node{}
	n.uid, n.gid, n.mtime = h.Uid, h.Gid, h.ModTime.Unix()

	n.mode = h.Mode & 0o7777
	switch h.Typeflag {
	case tar.TypeDir:
		n.children = make(map[string]*node)
		n.mode |= 0o40000
	case tar.TypeReg:
		blob, err := b.save(r, h.Size)
		if err != nil {
			return nil, err
		}

		n.blob, n.mode = blob, n.mode|0o100000
	case tar.TypeSymlink:
		// Homebrew debugfs splits batch lines at 1023 bytes. Include the
		// relative filename, quotes and newline in the command budget.
		base := path.Base(path.Clean(h.Name))
		if !literal(h.Linkname) || len(h.Linkname)+len("symlink \"./\" \"\"\n")+len(base) > 1023 {
			return nil, errors.New("unsupported symlink target")
		}

		n.target, n.mode = h.Linkname, n.mode|0o120000
	default:
		return nil, fmt.Errorf("unsupported tar type %d", h.Typeflag)
	}

	for k, v := range h.PAXRecords {
		key, ok := strings.CutPrefix(k, "SCHILY.xattr.")
		if !ok {
			continue
		}

		if !literal(key) || len(key) > 255 || strings.HasPrefix(key, "-") {
			return nil, errors.New("unsupported attribute name")
		}

		blob, err := b.save(strings.NewReader(v), int64(len(v)))
		if err != nil {
			return nil, err
		}

		if n.attrs == nil {
			n.attrs = make(map[string]string)
		}

		n.attrs[key] = blob
	}

	return n, nil
}

func (b *builder) parent(name string) (*node, error) {
	cur := b.root

	for part := range strings.SplitSeq(path.Dir(name), "/") {
		if part == "." {
			continue
		}

		if cur.children[part] == nil {
			b.entriesLeft--
			if b.entriesLeft < 0 {
				return nil, errors.New("too many guest directories")
			}

			cur.children[part] = directory()
		}

		cur = cur.children[part]
		if cur.children == nil {
			return nil, fmt.Errorf("non-directory parent of %q", name)
		}
	}

	return cur, nil
}

func (b *builder) whiteout(name string, h *tar.Header) error {
	target := strings.TrimPrefix(path.Base(name), ".wh.")
	if h.Typeflag != tar.TypeReg || h.Size != 0 || target == "" || target == "." || target == ".." {
		return fmt.Errorf("invalid whiteout %q", name)
	}

	parent, err := b.parent(name)
	if err != nil {
		return err
	}

	if target == ".wh..opq" {
		clear(parent.children)
		return nil
	}

	delete(parent.children, target)

	return nil
}

type change struct {
	name string
	link string
	file *node
}

func (b *builder) apply(c change) error {
	if c.name == "." {
		if c.file == nil || c.file.children == nil {
			return errors.New("cannot replace guest root")
		}

		c.file.children = b.root.children
		b.root = c.file

		return nil
	}

	parent, err := b.parent(c.name)
	if err != nil {
		return err
	}

	if c.link != "" {
		dir, err := b.parent(c.link)
		if err != nil {
			return err
		}

		c.file = dir.children[path.Base(c.link)]
		if c.file == nil || c.file.blob == "" {
			return fmt.Errorf("invalid hard link to %q", c.link)
		}
	}

	base := path.Base(c.name)
	if old := parent.children[base]; old != nil && old.children != nil && c.file.children != nil {
		c.file.children = old.children
	}

	parent.children[base] = c.file

	return nil
}

type input struct {
	ctx context.Context
	r   io.Reader
}

func (i *input) Read(p []byte) (int, error) {
	if err := i.ctx.Err(); err != nil {
		return 0, fmt.Errorf("read layer: %w", err)
	}

	n, err := i.r.Read(p)
	// Only the two zero blocks in a complete tar may end the layer.
	if n == 0 && errors.Is(err, io.EOF) {
		return 0, io.ErrUnexpectedEOF
	}

	return n, err //nolint:wrapcheck // Preserve io.EOF for archive/tar.
}

func (b *builder) layer(ctx context.Context, r io.Reader) error {
	stream := &io.LimitedReader{R: r, N: b.streamLeft}
	tr := tar.NewReader(&input{ctx: ctx, r: stream})
	seen := make(map[string]bool)

	var changes []change

	for {
		h, err := tr.Next()

		if stream.N == 0 {
			return errors.New("layer stream too large")
		}

		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("read layer header: %w", err)
		}

		b.entriesLeft--

		b.metadataLeft -= len(h.Name) + len(h.Linkname)
		for k, v := range h.PAXRecords {
			b.metadataLeft -= len(k) + len(v) + 64
		}

		if b.entriesLeft < 0 || b.metadataLeft < 0 {
			return errors.New("too much layer metadata")
		}

		name, err := clean(h.Name)
		if err != nil {
			return err
		}

		if seen[name] {
			return fmt.Errorf("duplicate layer path %q", name)
		}

		seen[name] = true
		if strings.HasPrefix(path.Base(name), ".wh.") {
			if err := b.whiteout(name, h); err != nil {
				return err
			}

			continue
		}

		c := change{}

		c.name = name
		if h.Typeflag == tar.TypeLink {
			c.link, err = clean(h.Linkname)
		} else {
			c.file, err = b.entry(h, tr)
		}

		if err != nil {
			return fmt.Errorf("extract %q: %w", name, err)
		}

		changes = append(changes, c)
	}

	if err := checkEnd(ctx, stream); err != nil {
		return err
	}

	b.streamLeft = stream.N

	// Whiteouts affect only lower layers, independent of tar order.
	for _, c := range changes {
		if err := b.apply(c); err != nil {
			return err
		}
	}

	return nil
}

func checkEnd(ctx context.Context, stream *io.LimitedReader) error {
	var padding [4096]byte

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("read layer padding: %w", err)
		}

		n, err := stream.Read(padding[:])
		if stream.N == 0 {
			return errors.New("layer stream too large")
		}

		for _, v := range padding[:n] {
			if v != 0 {
				return errors.New("unexpected data after layer")
			}
		}

		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read layer padding: %w", err)
		}
	}
}
