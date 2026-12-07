package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

const (
	newPath = "d/new"
	newData = "new"
)

func TestApplyOrderedLayers(t *testing.T) {
	t.Parallel()

	for _, opaqueFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(opaqueFirst), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			applyEntries(
				t,
				root,
				"plain",
				[]*tar.Header{{Name: "d/old", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg}},
				"old",
			)

			entries := []*tar.Header{
				{Name: newPath, Mode: 0o644, Size: 3, Typeflag: tar.TypeReg},
				{Name: "d/.wh..wh..opq", Typeflag: tar.TypeReg},
				{Name: "linked", Linkname: "a", Typeflag: tar.TypeLink},
				{Name: "a", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg},
			}
			if opaqueFirst {
				entries[0], entries[1] = entries[1], entries[0]
			}

			applyEntries(t, root, "gzip", entries, newData, "one")

			children, err := os.ReadDir(filepath.Join(root, "d"))
			if err != nil || len(children) != 1 || children[0].Name() != newData {
				t.Fatalf("opaque children = %v, %v", children, err)
			}

			a, err := os.Stat(filepath.Join(root, "a"))
			if err != nil {
				t.Fatal(err)
			}

			linked, err := os.Stat(filepath.Join(root, "linked"))
			if err != nil {
				t.Fatal(err)
			}

			if !os.SameFile(a, linked) {
				t.Fatal("hard link inode differs")
			}
		})
	}
}

func TestApplyRejectsEscape(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"../outside", "/outside", "link/outside", "hard"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, outside := t.TempDir(), t.TempDir()

			sentinel := filepath.Join(outside, "outside")
			if err := os.WriteFile(sentinel, []byte(safeContent), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
				t.Fatal(err)
			}

			entry := &tar.Header{Name: name, Mode: 0o644, Typeflag: tar.TypeReg, Size: 3}
			if name == "hard" {
				entry.Typeflag = tar.TypeLink
				entry.Linkname = "../outside"
				entry.Size = 0
			}

			layer, data := layerFixture(t, "plain", []*tar.Header{entry}, "bad")
			if err := Apply(root, layer, bytes.NewReader(data)); err == nil {
				t.Fatal("escape accepted")
			}

			got, err := os.ReadFile(sentinel)
			if err != nil || string(got) != safeContent {
				t.Fatalf("outside changed: %q, %v", got, err)
			}
		})
	}
}

func TestApplyRejectsDamagedLayer(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"digest", "size", "diffid", "truncated", "tar", "media"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			layer, data := layerFixture(
				t,
				"plain",
				[]*tar.Header{{Name: fileName, Mode: 0o644, Size: 3, Typeflag: tar.TypeReg}},
				newData,
			)

			switch kind {
			case "digest":
				layer.Digest = "sha256:" + fmt.Sprintf("%064d", 0)
			case "size":
				layer.Size++
			case "diffid":
				layer.DiffID = "sha256:" + fmt.Sprintf("%064d", 0)
			case "truncated":
				data = data[:515]
				layer.Size = int64(len(data))
				layer.Digest = digest(data)
				layer.DiffID = digest(data)
			case "tar":
				data[0] = '!'
				layer.Digest = digest(data)
				layer.DiffID = digest(data)
			case "media":
				layer.MediaType = "application/unknown"
			}

			if err := Apply(root, layer, bytes.NewReader(data)); err == nil {
				t.Fatal("damaged layer accepted")
			}

			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("failed validation changed root: %v, %v", entries, err)
			}
		})
	}
}

func TestApplyTypesAndCompression(t *testing.T) {
	t.Parallel()

	for _, compression := range []string{"plain", "gzip", "zstd"} {
		t.Run(compression, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			applyEntries(t, root, compression, []*tar.Header{
				{Name: "d", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg},
				{Name: "f/child", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg},
			}, "old", "old")
			applyEntries(t, root, compression, []*tar.Header{
				{Name: "d", Mode: 0o755, Typeflag: tar.TypeDir},
				{Name: newPath, Mode: 0o644, Size: 3, Typeflag: tar.TypeReg},
				{Name: "f", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg},
				{Name: "A", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg},
				{Name: "a", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg},
				{Name: "sym", Linkname: "/unchanged/../text", Typeflag: tar.TypeSymlink},
			}, newData, newData, "big", "low")

			for name, want := range map[string]string{newPath: newData, "f": newData, "A": "big", "a": "low"} {
				got, err := os.ReadFile(filepath.Join(root, name))
				if err != nil || string(got) != want {
					t.Fatalf("%s = %q, %v", name, got, err)
				}
			}

			target, err := os.Readlink(filepath.Join(root, "sym"))
			if err != nil || target != "/unchanged/../text" {
				t.Fatalf("symlink = %q, %v", target, err)
			}
		})
	}
}

func TestApplyMetadata(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		if os.Getenv("SBXR_REQUIRE_PRIVILEGED") == "1" {
			t.Fatal("required privileged metadata test is not running as root")
		}

		t.Skip("numeric ownership and devices require privileged ext4 fixture")
	}

	root := t.TempDir()

	var stat unix.Statfs_t
	if err := unix.Statfs(root, &stat); err != nil {
		t.Fatal(err)
	}

	if stat.Type != unix.EXT4_SUPER_MAGIC {
		t.Fatal("metadata test requires ext4")
	}

	applyEntries(t, root, "plain", []*tar.Header{
		{Name: "d", Mode: 0o2750, Uid: 123, Gid: 456, Typeflag: tar.TypeDir},
		{
			Name:     "d/file",
			Mode:     0o6751,
			Uid:      123,
			Gid:      456,
			Size:     3,
			Typeflag: tar.TypeReg,
			PAXRecords: map[string]string{
				"SCHILY.xattr.user.bytes":          "a\x00b",
				"SCHILY.xattr.security.capability": "\x01\x00\x00\x02\x00\x04\x00\x00" + string(make([]byte, 12)),
			},
		},
		{Name: "device", Mode: 0o600, Uid: 123, Gid: 456, Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3},
		{Name: "block", Mode: 0o600, Uid: 123, Gid: 456, Typeflag: tar.TypeBlock, Devmajor: 7, Devminor: 9},
	}, "abc")

	var got unix.Stat_t
	if err := unix.Stat(filepath.Join(root, "d", fileName), &got); err != nil {
		t.Fatal(err)
	}

	if got.Uid != 123 || got.Gid != 456 || got.Mode&0o7777 != 0o6751 {
		t.Fatalf("file metadata: %+v", got)
	}

	buf := make([]byte, 16)

	n, err := unix.Getxattr(filepath.Join(root, "d", fileName), "user.bytes", buf)
	if err != nil || !bytes.Equal(buf[:n], []byte{'a', 0, 'b'}) {
		t.Fatalf("xattr bytes = %q, size = %d, error = %v", buf, n, err)
	}

	capability := make([]byte, 24)

	n, err = unix.Getxattr(filepath.Join(root, "d", fileName), "security.capability", capability)
	if err != nil || n < 20 ||
		!bytes.Equal(capability[:20], append([]byte{1, 0, 0, 2, 0, 4, 0, 0}, make([]byte, 12)...)) {
		t.Fatalf("capability bytes = %x, size = %d, error = %v", capability, n, err)
	}

	if err := unix.Stat(filepath.Join(root, "d"), &got); err != nil {
		t.Fatal(err)
	}

	if got.Uid != 123 || got.Gid != 456 || got.Mode&0o7777 != 0o2750 {
		t.Fatalf("directory metadata: %+v", got)
	}

	if err := unix.Stat(filepath.Join(root, "device"), &got); err != nil {
		t.Fatal(err)
	}

	if got.Mode&unix.S_IFMT != unix.S_IFCHR || unix.Major(got.Rdev) != 1 || unix.Minor(got.Rdev) != 3 {
		t.Fatalf("device metadata: %+v", got)
	}

	if err := unix.Stat(filepath.Join(root, "block"), &got); err != nil {
		t.Fatal(err)
	}

	if got.Mode&unix.S_IFMT != unix.S_IFBLK || unix.Major(got.Rdev) != 7 || unix.Minor(got.Rdev) != 9 {
		t.Fatalf("block device metadata: %+v", got)
	}
}

func applyEntries(t *testing.T, root, compression string, entries []*tar.Header, contents ...string) {
	t.Helper()

	layer, data := layerFixture(t, compression, entries, contents...)
	if err := Apply(root, layer, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
}

func layerFixture(t *testing.T, compression string, entries []*tar.Header, contents ...string) (proto.Layer, []byte) {
	t.Helper()

	var raw bytes.Buffer

	writer := tar.NewWriter(&raw)

	for _, entry := range entries {
		entry = cloneHeader(entry)
		if os.Geteuid() != 0 {
			entry.Uid = os.Geteuid()
			entry.Gid = os.Getegid()
		}

		if err := writer.WriteHeader(entry); err != nil {
			t.Fatal(err)
		}

		if entry.Size > 0 {
			if _, err := writer.Write([]byte(contents[0])); err != nil {
				t.Fatal(err)
			}

			contents = contents[1:]
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	data := raw.Bytes()
	media := "application/vnd.oci.image.layer.v1.tar"

	var compressed bytes.Buffer

	switch compression {
	case "gzip":
		w := gzip.NewWriter(&compressed)
		w.Write(data)
		w.Close()

		data = compressed.Bytes()
		media += "+gzip"
	case "zstd":
		w, err := zstd.NewWriter(&compressed)
		if err != nil {
			t.Fatal(err)
		}

		w.Write(data)
		w.Close()

		data = compressed.Bytes()
		media += "+zstd"
	}

	return proto.Layer{
		Digest:    digest(data),
		DiffID:    digest(raw.Bytes()),
		Size:      int64(len(data)),
		MediaType: media,
	}, slices.Clone(
		data,
	)
}

func cloneHeader(header *tar.Header) *tar.Header { cloned := *header; return &cloned }
func digest(data []byte) string                  { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }

func TestApplyWhiteoutPreservesSameLayerEntry(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	applyEntries(t, root, "plain", []*tar.Header{{Name: "a", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3}}, "old")
	applyEntries(t, root, "plain", []*tar.Header{
		{Name: "a", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3},
		{Name: ".wh.a", Typeflag: tar.TypeReg},
	}, "now")

	data, err := os.ReadFile(filepath.Join(root, "a"))
	if err != nil || string(data) != "now" {
		t.Fatalf("same-layer entry = %q, %v", data, err)
	}
}

func TestApplyRejectsWhiteoutTraversal(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"d/.wh...", "d/.wh..", ".wh."} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, safeContent), []byte(safeContent), 0o600); err != nil {
				t.Fatal(err)
			}

			layer, data := layerFixture(t, "plain", []*tar.Header{{Name: name, Typeflag: tar.TypeReg}})
			if err := Apply(root, layer, bytes.NewReader(data)); err == nil {
				t.Fatal("invalid whiteout accepted")
			}

			if _, err := os.Stat(filepath.Join(root, safeContent)); err != nil {
				t.Fatal("whiteout removed sibling", err)
			}
		})
	}
}
