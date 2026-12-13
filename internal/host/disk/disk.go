package disk

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// LookupTool resolves a host e2fsprogs command before changing the command's
// working directory to the image staging directory.
func LookupTool(name string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate sbxr: %w", err)
	}

	return lookupTool(exe, name)
}

func lookupTool(exe, name string) (string, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return "", fmt.Errorf("invalid tool name %q", name)
	}

	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "", fmt.Errorf("resolve sbxr: %w", err)
	}

	if bin := filepath.Dir(resolved); filepath.Base(bin) == "bin" {
		candidate := filepath.Join(filepath.Dir(bin), "libexec", "sbxr", name)
		if path, err := exec.LookPath(candidate); err == nil {
			return path, nil
		}
	}

	if path, err := exec.LookPath(name); err == nil && filepath.IsAbs(path) {
		return path, nil
	}

	// Homebrew keeps e2fsprogs off PATH in a development checkout.
	path, err := exec.LookPath("/opt/homebrew/opt/e2fsprogs/sbin/" + name)
	if err != nil {
		return "", fmt.Errorf("cannot find %s: install e2fsprogs and add its sbin directory to PATH", name)
	}

	return path, nil
}

// Create installs ordered, uncompressed OCI layer tar streams without mounting
// the disk. The destination must be absent in a trusted private directory.
func Create(ctx context.Context, path string, capacity int64, layers []io.Reader) error {
	if capacity <= 0 || capacity > 1<<50 || capacity%4096 != 0 || len(layers) > 1024 {
		return errors.New("invalid ext4 capacity or layer count")
	}

	dir, err := os.MkdirTemp(filepath.Dir(path), ".disk-*")
	if err != nil {
		return fmt.Errorf("create staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	work, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open staging directory: %w", err)
	}
	defer func() { _ = work.Close() }()

	b := builder{
		root: directory(), work: work, bytesLeft: capacity, streamLeft: capacity + 512<<20,
		entriesLeft: 500000, metadataLeft: 64 << 20, serial: 0,
	}
	for i, r := range layers {
		if err = b.layer(ctx, r); err != nil {
			return fmt.Errorf("layer %d: %w", i, err)
		}
	}

	if err := format(ctx, dir, work, capacity, b.root); err != nil {
		return err
	}

	if err = os.Link(filepath.Join(dir, "disk"), path); err != nil {
		return fmt.Errorf("publish disk: %w", err)
	}

	return nil
}

func format(ctx context.Context, dir string, work *os.Root, capacity int64, root *node) error {
	mke2fs, err := LookupTool("mke2fs")
	if err != nil {
		return err
	}

	debugfs, err := LookupTool("debugfs")
	if err != nil {
		return err
	}

	f, err := work.OpenFile("disk", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("create disk: %w", err)
	}

	if err = errors.Join(f.Truncate(capacity), f.Close()); err != nil {
		return fmt.Errorf("size disk: %w", err)
	}

	mk := exec.CommandContext(ctx, mke2fs, "-q", "-F", "-t", "ext4", "-b", "4096", "disk")

	mk.Dir = dir
	if out, err := mk.CombinedOutput(); err != nil {
		return fmt.Errorf("format disk: %w: %s", err, out)
	}

	batch, err := work.Create("commands")
	if err != nil {
		return fmt.Errorf("create disk commands: %w", err)
	}
	defer func() { _ = batch.Close() }()

	w := bufio.NewWriter(batch)
	// Flush reports the first write error from the entire batch.
	_, _ = fmt.Fprintln(w, "rmdir /lost+found")

	linkDir := ""
	if root.count() {
		linkDir = root.linkDir()
		_, _ = fmt.Fprintf(w, "mkdir %s\n", linkDir)
	}

	root.write(w, "/", linkDir)

	if err = w.Flush(); err != nil {
		return fmt.Errorf("write disk commands: %w", err)
	}

	if _, err = batch.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind disk commands: %w", err)
	}

	cmd := exec.CommandContext(ctx, debugfs, "-w", "-f", "-", "disk")
	cmd.Dir, cmd.Stdin = dir, batch

	var diag diagnostics

	cmd.Stderr = &diag
	if err = cmd.Run(); err != nil {
		return fmt.Errorf("populate disk: %w: %s", err, diag.text)
	}
	// debugfs reports individual command failures on stderr with exit status 0.
	banner, rest, ok := strings.Cut(diag.text, "\n")
	if !ok || !strings.HasPrefix(banner, "debugfs ") || rest != "" {
		return fmt.Errorf("populate disk: %s", diag.text)
	}

	return nil
}

type diagnostics struct{ text string }

func (d *diagnostics) Write(p []byte) (int, error) {
	if len(d.text)+len(p) > 4096 {
		return 0, errors.New("too many disk errors")
	}

	d.text += string(p)

	return len(p), nil
}

// Count names per inode and report whether any inode needs a temporary link.
func (n *node) count() bool {
	n.links++
	hasLinks := n.links > 1

	for _, child := range n.children {
		if child.count() {
			hasLinks = true
		}
	}

	return hasLinks
}

// Hard links need a short absolute source even across deeply nested directories.
func (n *node) linkDir() string {
	for i := 0; ; i++ {
		name := fmt.Sprintf(".sbxr-links-%d", i)
		if n.children[name] == nil {
			return "/" + name
		}
	}
}

// Unlike write, debugfs ln cannot grow a full directory. Reserve space for
// dot entries, checksums and up to one unusable record per 4 KiB block.
func (n *node) reserve(w *bufio.Writer) {
	total, largest := 24, 0
	hasLinks := false

	for part, child := range n.children {
		size := (8 + len(part) + 3) &^ 3
		total += size
		largest = max(largest, size)
		hasLinks = hasLinks || child.links > 1
	}

	if !hasLinks {
		return
	}

	for free := 4096 - 12; total > free; total -= free - largest {
		_, _ = fmt.Fprintln(w, "expand_dir .")
	}
}

func (n *node) write(w *bufio.Writer, name, linkDir string) {
	switch {
	case n.children != nil:
		if name != "/" {
			_, _ = fmt.Fprintf(w, "mkdir \"%s\"\ncd \"%s\"\n", name, name)
		}

		n.reserve(w)

		for _, part := range slices.Sorted(maps.Keys(n.children)) {
			// Prefix guest names so debugfs cannot interpret options or inode numbers.
			n.children[part].write(w, "./"+part, linkDir)
		}

		if name != "/" {
			_, _ = fmt.Fprintln(w, "cd ..")
		}

		if name == "/" && linkDir != "" {
			_, _ = fmt.Fprintf(w, "rmdir %s\n", linkDir)
		}
	case n.links > 1:
		n.link(w, name, linkDir)
		return
	case n.blob != "":
		_, _ = fmt.Fprintf(w, "write %s \"%s\"\n", n.blob, name)
	default:
		_, _ = fmt.Fprintf(w, "symlink \"%s\" \"%s\"\n", name, n.target)
	}

	n.metadata(w, name)
}

func (n *node) link(w *bufio.Writer, name, linkDir string) {
	anchor := linkDir + "/" + n.blob
	if n.written == 0 {
		_, _ = fmt.Fprintf(w, "write %s %s\n", n.blob, anchor)
		// Neither ln nor unlink updates the inode's link count.
		_, _ = fmt.Fprintf(w, "sif %s links_count %d\n", anchor, n.links)
		n.metadata(w, anchor)
	}

	_, _ = fmt.Fprintf(w, "ln %s \"%s\"\n", anchor, name)

	n.written++
	if n.written == n.links {
		_, _ = fmt.Fprintf(w, "unlink %s\n", anchor)
	}
}

func (n *node) metadata(w *bufio.Writer, name string) {
	_, _ = fmt.Fprintf(w, "sif \"%s\" mode %#o\n", name, n.mode)
	_, _ = fmt.Fprintf(w, "sif \"%s\" uid %d\n", name, n.uid)
	_, _ = fmt.Fprintf(w, "sif \"%s\" gid %d\n", name, n.gid)
	_, _ = fmt.Fprintf(w, "sif \"%s\" mtime @%d\n", name, n.mtime)

	for key, blob := range n.attrs {
		_, _ = fmt.Fprintf(w, "ea_set -f %s \"%s\" \"%s\"\n", blob, name, key)
	}
}
