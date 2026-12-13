package disk

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func layer(t *testing.T, entries ...tar.Header) io.Reader {
	t.Helper()

	var buf bytes.Buffer

	w := tar.NewWriter(&buf)
	for _, h := range entries {
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}

		if _, err := w.Write(bytes.Repeat([]byte("x"), int(h.Size))); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return &buf
}

func tool(t *testing.T, name string) string {
	t.Helper()

	path, err := LookupTool(name)
	if err != nil {
		t.Skip(err)
	}

	return path
}

func TestLookupTool(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "Cellar", "sbxr", "1")
	bin := filepath.Join(prefix, "bin")
	libexec := filepath.Join(prefix, "libexec", "sbxr")

	for _, dir := range []string{bin, libexec} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	for _, path := range []string{filepath.Join(bin, "sbxr"), filepath.Join(root, "debugfs")} {
		if err := os.WriteFile(path, nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	exe := filepath.Join(root, "sbxr")
	if err := os.Symlink(filepath.Join(bin, "sbxr"), exe); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", root)

	if got, err := lookupTool(exe, "debugfs"); err != nil || got != filepath.Join(root, "debugfs") {
		t.Fatalf("PATH lookup: %q, %v", got, err)
	}

	link := filepath.Join(libexec, "debugfs")
	if err := os.Symlink(filepath.Join(root, "debugfs"), link); err != nil {
		t.Fatal(err)
	}

	got, err := lookupTool(exe, "debugfs")
	if err != nil || filepath.Base(filepath.Dir(got)) != "sbxr" {
		t.Fatalf("formula lookup: %q, %v", got, err)
	}

	t.Chdir(root)
	t.Setenv("PATH", ".")

	if err := os.WriteFile("guest-tool", nil, 0o700); err != nil {
		t.Fatal(err)
	}

	if got, err := lookupTool(exe, "guest-tool"); err == nil {
		t.Fatalf("accepted working directory executable %q", got)
	}
}

func TestOfflineDisk(t *testing.T) {
	t.Parallel()

	tool(t, "mke2fs")
	debugfs := tool(t, "debugfs")
	e2fsck := tool(t, "e2fsck")

	base := io.MultiReader(layer(t, tar.Header{Name: "a/old"}, tar.Header{Name: "gone"}), bytes.NewReader(make([]byte, 4096)))
	top := layer(t, tar.Header{Name: "a/new", Mode: 0o755, Size: 3, Uid: 123}, tar.Header{Name: "a/.wh..wh..opq"}, tar.Header{Name: ".wh.gone"}, tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "a/new"}, tar.Header{Name: "sym", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0o777})

	dst := filepath.Join(t.TempDir(), "image")
	if err := Create(t.Context(), dst, 32<<20, []io.Reader{base, top}); err != nil {
		t.Fatal(err)
	}

	if out, err := exec.CommandContext(t.Context(), e2fsck, "-fn", dst).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	read := func(command string) string {
		out, err := exec.CommandContext(t.Context(), debugfs, "-R", command, dst).Output()
		if err != nil {
			t.Fatal(err)
		}

		return string(out)
	}
	if read("cat /hard") != "xxx" || !strings.Contains(read("stat /sym"), "/etc/passwd") || !strings.Contains(read("stat /a/new"), "0755") {
		t.Error("wrong files or metadata")
	}

	if strings.Contains(read("ls /a"), "old") || strings.Contains(read("ls /"), "gone") {
		t.Error("whiteout failed")
	}

	if err := Create(t.Context(), dst, 32<<20, nil); err == nil || read("cat /hard") != "xxx" {
		t.Error("overwrote disk")
	}
}

func TestLargeLinkDirectory(t *testing.T) {
	t.Parallel()

	tool(t, "mke2fs")
	debugfs := tool(t, "debugfs")
	e2fsck := tool(t, "e2fsck")

	dir := strings.Repeat(strings.Repeat("a", 240)+"/", 6)
	source := strings.Repeat(strings.Repeat("b", 240)+"/", 6) + "file"

	entries := make([]tar.Header, 1, 101)

	entries[0] = tar.Header{Name: source, Size: 1}
	for i := range 100 {
		entries = append(entries, tar.Header{Name: fmt.Sprintf("%slink-%03d-%s", dir, i, strings.Repeat("x", 230)), Typeflag: tar.TypeLink, Linkname: source})
	}

	entries = append(entries,
		tar.Header{Name: ".sbxr-links-0", Size: 2},
		tar.Header{Name: dir + "<2>", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0o777},
	)

	dst := filepath.Join(t.TempDir(), "image")
	if err := Create(t.Context(), dst, 64<<20, []io.Reader{layer(t, entries...)}); err != nil {
		t.Fatal(err)
	}

	if out, err := exec.CommandContext(t.Context(), e2fsck, "-fn", dst).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	if out, err := exec.CommandContext(t.Context(), debugfs, "-R", "cat /"+entries[100].Name, dst).Output(); err != nil || string(out) != "x" {
		t.Fatalf("last link: %q, %v", out, err)
	}

	if out, err := exec.CommandContext(t.Context(), debugfs, "-R", "stat /"+source, dst).Output(); err != nil || !bytes.Contains(out, []byte("Links: 101")) {
		t.Fatalf("source: %q, %v", out, err)
	}

	if out, err := exec.CommandContext(t.Context(), debugfs, "-R", "stat /"+dir+"<2>", dst).Output(); err != nil || !bytes.Contains(out, []byte("/etc/passwd")) {
		t.Fatalf("symlink: %q, %v", out, err)
	}
}

func TestLiteralBackslashes(t *testing.T) {
	t.Parallel()

	tool(t, "mke2fs")
	debugfs := tool(t, "debugfs")

	const (
		unit     = `system-systemd\x2dcryptsetup.slice`
		trailing = `double\\and-trailing\`
	)

	dst := filepath.Join(t.TempDir(), "image")

	stream := layer(t, tar.Header{Name: unit}, tar.Header{Name: trailing})
	if err := Create(t.Context(), dst, 32<<20, []io.Reader{stream}); err != nil {
		t.Fatal(err)
	}

	// Read the directory block directly so no filename parser can mask a change.
	out, err := exec.CommandContext(t.Context(), debugfs, "-R", "blocks /", dst).Output()
	if err != nil {
		t.Fatal(err)
	}

	block, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var data [4096]byte
	if _, err := f.ReadAt(data[:], block*4096); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{unit, trailing} {
		// ext4_dir_entry_2 stores name length and file type immediately before the name.
		if !bytes.Contains(data[:], append([]byte{byte(len(name)), 1}, name...)) {
			t.Errorf("missing exact regular file name %q", name)
		}
	}
}

func TestSymlinkCommandLimit(t *testing.T) {
	t.Parallel()

	name := strings.Repeat("x", 255)
	target := strings.Repeat("a", 1023-len("symlink \"./\" \"\"\n")-len(name))
	h := tar.Header{Name: name + "/.", Typeflag: tar.TypeSymlink, Linkname: target}

	var b builder
	if _, err := b.entry(&h, nil); err != nil {
		t.Fatal(err)
	}

	h.Linkname += "x"
	if _, err := b.entry(&h, nil); err == nil {
		t.Fatal("accepted a symlink command exceeding the debugfs line limit")
	}
}

func TestRejectUnsafe(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	joined := io.MultiReader(layer(t, tar.Header{Name: "first"}), layer(t, tar.Header{Name: "second"}))
	if err := Create(t.Context(), filepath.Join(dir, "disk"), 32<<20, []io.Reader{joined}); err == nil || !strings.Contains(err.Error(), "unexpected data after layer") {
		t.Fatalf("expected trailing data error, got %v", err)
	}

	truncated := io.LimitReader(layer(t, tar.Header{Name: "file"}), 512)
	if err := Create(t.Context(), filepath.Join(dir, "disk"), 32<<20, []io.Reader{truncated}); err == nil || !strings.Contains(err.Error(), "unexpected EOF") {
		t.Fatalf("expected truncated tar error, got %v", err)
	}

	for _, h := range []tar.Header{
		{Name: "../outside"},
		{Name: "/outside"},
		{Name: "a/../outside"},
		{Name: "a\n!command"},
		{Name: `a"b`},
		{Name: `a\"b`},
		{Name: "a\\\n!command"},
		{Name: "a\\\r!command"},
		{Name: "symlink", Typeflag: tar.TypeSymlink, Linkname: `a\"b`},
		{Name: strings.Repeat("x", 256)},
		{Name: "link/file"},
		{Name: "link/.wh.file"},
		{Name: "hard", Typeflag: tar.TypeLink, Linkname: "../outside"},
		{Name: "big", Size: 4097},
	} {
		stream := layer(t, tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: dir}, h)
		if err := Create(t.Context(), filepath.Join(dir, "disk"), 4096, []io.Reader{stream}); err == nil {
			t.Errorf("accepted %q", h.Name)
		}
	}

	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("left files: %v (%v)", files, err)
	}
}
