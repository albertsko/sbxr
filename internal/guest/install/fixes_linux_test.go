package install

import (
	"archive/tar"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const (
	targetName  = "target"
	safeContent = "safe"
	fileName    = "file"
)

func TestWhiteoutsDoNotFollowLowerSymlinks(t *testing.T) {
	t.Parallel()

	for _, targetKind := range []string{"inside", "outside"} {
		for _, marker := range []string{
			"d/.wh.victim", "d/.wh..wh..opq", "d/nested/.wh.victim", "d/nested/.wh..wh..opq",
		} {
			t.Run(targetKind+"/"+marker, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				target := filepath.Join(root, targetName)
				linkTarget := targetName

				if targetKind == "outside" {
					target = t.TempDir()
					linkTarget = target
				}

				if err := os.MkdirAll(filepath.Join(target, "nested"), 0o755); err != nil {
					t.Fatal(err)
				}

				for _, name := range []string{"victim", "nested/victim"} {
					if err := os.WriteFile(filepath.Join(target, name), []byte(safeContent), 0o644); err != nil {
						t.Fatal(err)
					}
				}

				if err := os.Symlink(linkTarget, filepath.Join(root, "d")); err != nil {
					t.Fatal(err)
				}

				applyEntries(t, root, "plain", []*tar.Header{
					{Name: "d", Typeflag: tar.TypeDir, Mode: 0o755},
					{Name: marker, Typeflag: tar.TypeReg},
					{Name: "d/new", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3},
				}, "new")

				for _, name := range []string{"victim", "nested/victim"} {
					got, err := os.ReadFile(filepath.Join(target, name))
					if err != nil || string(got) != safeContent {
						t.Fatalf("whiteout changed target %s: %q, %v", name, got, err)
					}
				}
			})
		}
	}
}

func TestTruncatedTarCannotApplyWhiteout(t *testing.T) {
	t.Parallel()

	for _, cut := range []int{1026, 1027, 1536, 2048} {
		t.Run(fmt.Sprint(cut), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()

			keep := filepath.Join(root, "keep")
			if err := os.WriteFile(keep, []byte(safeContent), 0o600); err != nil {
				t.Fatal(err)
			}

			layer, data := layerFixture(t, "plain", []*tar.Header{
				{Name: ".wh.keep", Typeflag: tar.TypeReg},
				{Name: fileName, Typeflag: tar.TypeReg, Mode: 0o600, Size: 3},
			}, "new")
			data = data[:cut]
			layer.Digest = digest(data)
			layer.DiffID = digest(data)

			layer.Size = int64(len(data))
			if err := Apply(root, layer, bytes.NewReader(data)); err == nil {
				t.Fatal("truncated tar accepted")
			}

			got, err := os.ReadFile(keep)
			if err != nil || string(got) != safeContent {
				t.Fatalf("invalid archive applied whiteout: %q, %v", got, err)
			}
		})
	}
}

func TestHardlinkTargetIsNormalized(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	applyEntries(t, root, "plain", []*tar.Header{
		{Name: "alias", Typeflag: tar.TypeLink, Linkname: "./a/"},
		{Name: "a", Typeflag: tar.TypeReg, Mode: 0o600, Size: 3},
	}, "abc")

	a, err := os.Stat(filepath.Join(root, "a"))
	if err != nil {
		t.Fatal(err)
	}

	alias, err := os.Stat(filepath.Join(root, "alias"))
	if err != nil || !os.SameFile(a, alias) {
		t.Fatalf("normalized link differs: %v", err)
	}
}

func TestApplyFIFOAndUserXattr(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	applyEntries(t, root, "plain", []*tar.Header{{Name: "fifo", Typeflag: tar.TypeFifo, Mode: 0o600}})

	info, err := os.Lstat(filepath.Join(root, "fifo"))
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("not a FIFO: %v, %v", info, err)
	}

	probe := filepath.Join(root, "probe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := unix.Setxattr(probe, "user.probe", []byte("supported"), 0); err != nil {
		if err == unix.ENOTSUP {
			t.Skip("filesystem does not support user xattrs")
		}

		t.Fatal(err)
	}

	applyEntries(
		t,
		root,
		"plain",
		[]*tar.Header{
			{
				Name:       fileName,
				Typeflag:   tar.TypeReg,
				Mode:       0o600,
				Size:       3,
				PAXRecords: map[string]string{"SCHILY.xattr.user.bytes": "a\x00b"},
			},
		},
		"abc",
	)

	buf := make([]byte, 16)

	n, err := unix.Getxattr(filepath.Join(root, fileName), "user.bytes", buf)
	if err != nil || n != 3 || !bytes.Equal(buf[:n], []byte{'a', 0, 'b'}) {
		t.Fatalf("user xattr = %x, size %d, %v", buf, n, err)
	}
}

func TestDeferredEntriesSurviveUnrelatedFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	entries := make([]*tar.Header, 0, 2000)
	contents := make([]string, 0, 1000)

	for i := range 500 {
		entries = append(entries, &tar.Header{Name: fmt.Sprintf("d%d", i), Typeflag: tar.TypeDir, Mode: 0o755},
			&tar.Header{Name: fmt.Sprintf("alias%d", i), Typeflag: tar.TypeLink, Linkname: fmt.Sprintf("source%d", i)})
	}

	for i := range 500 {
		entries = append(
			entries,
			&tar.Header{Name: fmt.Sprintf("d%d/file", i), Typeflag: tar.TypeReg, Mode: 0o600, Size: 1},
		)
		contents = append(contents, "x")
	}

	for i := range 500 {
		entries = append(
			entries,
			&tar.Header{Name: fmt.Sprintf("source%d", i), Typeflag: tar.TypeReg, Mode: 0o600, Size: 1},
		)
		contents = append(contents, "y")
	}

	applyEntries(t, root, "plain", entries, contents...)

	for i := range 500 {
		source, err := os.Stat(filepath.Join(root, fmt.Sprintf("source%d", i)))
		if err != nil {
			t.Fatal(err)
		}

		alias, err := os.Stat(filepath.Join(root, fmt.Sprintf("alias%d", i)))
		if err != nil || !os.SameFile(source, alias) {
			t.Fatalf("link %d differs: %v", i, err)
		}
	}
}

func TestDirectoryOrderFinalizesRootLast(t *testing.T) {
	t.Parallel()

	names := []string{".", "a", "a/b", "b"}
	sortDirectoryNames(names)

	if names[len(names)-1] != "." || names[0] != "a/b" {
		t.Fatalf("unsafe directory order: %v", names)
	}
}

func TestXattrFallbackDoesNotFollowSymlinks(t *testing.T) {
	t.Parallel()
	root, outside := t.TempDir(), t.TempDir()

	target := filepath.Join(outside, targetName)
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(target, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, fileName), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := unix.Setxattr(filepath.Join(root, fileName), "user.probe", []byte("supported"), 0); err != nil {
		if err == unix.ENOTSUP {
			t.Skip("filesystem does not support user xattrs")
		}

		t.Fatal(err)
	}

	parent, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()

	if err := setXattrViaProc(int(parent.Fd()), fileName, "user.test", []byte("yes")); err != nil {
		t.Fatal(err)
	}

	if err := setXattrViaProc(int(parent.Fd()), "link", "user.test", []byte("bad")); err == nil {
		t.Fatal("symlink xattr accepted")
	}

	value := make([]byte, 16)

	n, err := unix.Getxattr(filepath.Join(root, fileName), "user.test", value)
	if err != nil || n != 3 || string(value[:n]) != "yes" {
		t.Fatalf("fallback xattr = %q, %d, %v", value, n, err)
	}

	if _, err := unix.Getxattr(target, "user.test", value); err != unix.ENODATA {
		t.Fatalf("outside xattr changed: %v", err)
	}
}

func TestReplacingDirectoryCancelsForwardLinks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	applyEntries(t, root, "plain", []*tar.Header{
		{Name: "d", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "d/alias", Typeflag: tar.TypeLink, Linkname: targetName},
		{Name: "d", Typeflag: tar.TypeReg, Mode: 0o600, Size: 1},
		{Name: "first", Typeflag: tar.TypeLink, Linkname: "second"},
		{Name: "second", Typeflag: tar.TypeLink, Linkname: targetName},
		{Name: targetName, Typeflag: tar.TypeReg, Mode: 0o600, Size: 1},
	}, "x", "y")

	got, err := os.ReadFile(filepath.Join(root, "d"))
	if err != nil || string(got) != "x" {
		t.Fatalf("replacement = %q, %v", got, err)
	}

	target, err := os.Stat(filepath.Join(root, targetName))
	if err != nil {
		t.Fatal(err)
	}

	first, err := os.Stat(filepath.Join(root, "first"))
	if err != nil || !os.SameFile(target, first) {
		t.Fatalf("forward chain differs: %v", err)
	}
}

func TestRequiredPrivilegeRejectsNonRoot(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("non-root guard runs in the ordinary Linux test job")
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), executable, "-test.run=^TestApplyMetadata$")

	command.Env = append(os.Environ(), "SBXR_REQUIRE_PRIVILEGED=1")

	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "required privileged metadata test is not running as root") {
		t.Fatalf("required metadata test did not fail: %v, %s", err, output)
	}
}

func TestDanglingTarExtensionsCannotApplyWhiteout(t *testing.T) {
	t.Parallel()

	for _, format := range []tar.Format{tar.FormatGNU, tar.FormatPAX} {
		for _, endBlocks := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/%d", format, endBlocks), func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()

				keep := filepath.Join(root, "keep")
				if err := os.WriteFile(keep, []byte(safeContent), 0o600); err != nil {
					t.Fatal(err)
				}

				layer, data := layerFixture(t, "plain", []*tar.Header{
					{Name: ".wh.keep", Typeflag: tar.TypeReg},
					{Name: strings.Repeat("n", 512), Typeflag: tar.TypeReg, Format: format},
				})

				extension := data[512:1024]
				if extension[156] != tar.TypeGNULongName && extension[156] != tar.TypeXHeader {
					t.Fatal("fixture did not produce an extension")
				}

				size, err := strconv.ParseInt(strings.Trim(string(extension[124:136]), "\x00 "), 8, 64)
				if err != nil {
					t.Fatal(err)
				}
				// Keep only the extension header and payload, omitting the member it describes.
				data = append(data[:1024+(size+511)/512*512:1024+(size+511)/512*512], make([]byte, endBlocks*512)...)
				layer.Digest = digest(data)
				layer.DiffID = digest(data)

				layer.Size = int64(len(data))
				if err := Apply(root, layer, bytes.NewReader(data)); err == nil {
					t.Fatal("dangling tar extension accepted")
				}

				got, err := os.ReadFile(keep)
				if err != nil || string(got) != safeContent {
					t.Fatalf("dangling extension applied whiteout: %q, %v", got, err)
				}
			})
		}
	}
}

func TestForwardHardlinkThroughParentSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	applyEntries(t, root, "plain", []*tar.Header{
		{Name: "real", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "alias", Typeflag: tar.TypeSymlink, Linkname: "real"},
		{Name: "other", Typeflag: tar.TypeSymlink, Linkname: "."},
	})
	applyEntries(t, root, "plain", []*tar.Header{
		{Name: "chained", Typeflag: tar.TypeLink, Linkname: "other/resolved-link"},
		{Name: "resolved-link", Typeflag: tar.TypeLink, Linkname: "alias/file"},
		{Name: "real/file", Typeflag: tar.TypeReg, Mode: 0o600, Size: 3},
	}, "abc")

	source, err := os.Stat(filepath.Join(root, "real", fileName))
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"alias/file", "resolved-link", "chained"} {
		linked, err := os.Stat(filepath.Join(root, name))
		if err != nil || !os.SameFile(source, linked) {
			t.Fatalf("hardlink %s differs: %v", name, err)
		}
	}
}

func TestRemainingHardlinksRejectMissingAndCyclicTargets(t *testing.T) {
	t.Parallel()

	for _, target := range []string{"missing", "cycle-a"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()

			layer, data := layerFixture(t, "plain", []*tar.Header{
				{Name: "cycle-a", Typeflag: tar.TypeLink, Linkname: "cycle-b"},
				{Name: "cycle-b", Typeflag: tar.TypeLink, Linkname: target},
			})
			if err := Apply(root, layer, bytes.NewReader(data)); err == nil {
				t.Fatal("unresolved hardlink accepted")
			}
		})
	}
}

func TestForwardHardlinkBindsBeforeParentSymlinkReplacement(t *testing.T) {
	t.Parallel()

	const (
		original    = "original-tree"
		replacement = "replacement-tree"
		alias       = "parent-link"
		bound       = "bound-inode"
	)

	for _, trigger := range []string{"regular-entry", "symlink-entry"} {
		t.Run(trigger, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			lower := []*tar.Header{
				{Name: original, Typeflag: tar.TypeDir, Mode: 0o755},
				{Name: replacement, Typeflag: tar.TypeDir, Mode: 0o755},
				{Name: replacement + "/" + fileName, Typeflag: tar.TypeReg, Mode: 0o600, Size: 3},
			}
			lowerContents := []string{"old"}
			arrival := &tar.Header{Name: original + "/" + fileName, Typeflag: tar.TypeReg, Mode: 0o600, Size: 3}
			upperContents := []string{"new"}

			if trigger == "regular-entry" {
				lower = append(lower, &tar.Header{Name: alias, Typeflag: tar.TypeSymlink, Linkname: original})
			} else {
				lower = append(lower, arrival)
				lowerContents = append(lowerContents, "new")
				arrival = &tar.Header{Name: alias, Typeflag: tar.TypeSymlink, Linkname: original}
				upperContents = nil
			}

			applyEntries(t, root, "plain", lower, lowerContents...)
			applyEntries(t, root, "plain", []*tar.Header{
				{Name: bound, Typeflag: tar.TypeLink, Linkname: alias + "/" + fileName},
				arrival,
				{Name: alias, Typeflag: tar.TypeSymlink, Linkname: replacement},
			}, upperContents...)

			first, err := os.Stat(filepath.Join(root, original, fileName))
			if err != nil {
				t.Fatal(err)
			}

			later, err := os.Stat(filepath.Join(root, replacement, fileName))
			if err != nil {
				t.Fatal(err)
			}

			linked, err := os.Stat(filepath.Join(root, bound))
			if err != nil {
				t.Fatal(err)
			}

			if !os.SameFile(first, linked) || os.SameFile(later, linked) {
				t.Fatal("forward link bound after its parent symlink changed")
			}
		})
	}
}

const temporaryParent = "parent"

func TestForwardHardlinkWaitsThroughTemporaryFileParent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	applyEntries(t, root, "plain", []*tar.Header{
		{Name: "bound", Typeflag: tar.TypeLink, Linkname: "parent/" + fileName},
		{Name: temporaryParent, Typeflag: tar.TypeReg, Mode: 0o600, Size: 3},
		{Name: temporaryParent, Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "parent/" + fileName, Typeflag: tar.TypeReg, Mode: 0o600, Size: 3},
	}, "tmp", "new")

	target, err := os.Stat(filepath.Join(root, temporaryParent, fileName))
	if err != nil {
		t.Fatal(err)
	}

	linked, err := os.Stat(filepath.Join(root, "bound"))
	if err != nil {
		t.Fatal(err)
	}

	if !os.SameFile(target, linked) {
		t.Fatal("forward hardlink does not share the final target inode")
	}
}

func TestForwardHardlinkWithExistingTemporaryFileParent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	applyEntries(t, root, "plain", []*tar.Header{
		{Name: temporaryParent, Typeflag: tar.TypeReg, Mode: 0o600, Size: 3},
		{Name: "bound", Typeflag: tar.TypeLink, Linkname: "parent/" + fileName},
		{Name: temporaryParent, Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "parent/" + fileName, Typeflag: tar.TypeReg, Mode: 0o600, Size: 3},
	}, "tmp", "new")

	target, err := os.Stat(filepath.Join(root, temporaryParent, fileName))
	if err != nil {
		t.Fatal(err)
	}

	linked, err := os.Stat(filepath.Join(root, "bound"))
	if err != nil {
		t.Fatal(err)
	}

	if !os.SameFile(target, linked) {
		t.Fatal("forward hardlink does not share the final target inode")
	}
}
