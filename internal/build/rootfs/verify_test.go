package rootfs

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const statFixture = `debugfs: stat "/file"
Inode: 12   Type: regular    Mode:  0644   Flags: 0x80000
User:  1000   Group:  1001   Project: 0   Size: 3
 mtime: 0x0000002a:00000000 -- Thu Jan 1 00:00:42 1970
Extended attributes:
  security.capability (20)
debugfs: stat "/link"
Inode: 12   Type: regular    Mode:  0644
`

func TestMetadata(t *testing.T) {
	t.Parallel()

	stats, err := parseStats(statFixture)
	if err != nil {
		t.Fatal(err)
	}

	member := &tar.Header{
		Name: "file", Typeflag: tar.TypeReg, Mode: 0o644, Uid: 1000, Gid: 1001,
		Size: 3, ModTime: time.Unix(42, 0),
		PAXRecords: map[string]string{"SCHILY.xattr.security.capability": strings.Repeat("x", 20)},
	}
	if err := check(member, stats["/file"], stats); err != nil {
		t.Fatal(err)
	}

	for _, field := range []string{"type", "mode", "uid", "gid", "size", "mtime", "xattrs"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()

			changed := *member

			switch field {
			case "type":
				changed.Typeflag = tar.TypeDir
			case "mode":
				changed.Mode = 0o4755
			case "uid":
				changed.Uid++
			case "gid":
				changed.Gid++
			case "size":
				changed.Size++
			case "mtime":
				changed.ModTime = time.Unix(43, 0)
			case "xattrs":
				changed.PAXRecords = nil
			}

			if err := check(&changed, stats["/file"], stats); err == nil {
				t.Fatal("accepted metadata mismatch", field)
			}
		})
	}
}

func TestSpecialMetadata(t *testing.T) {
	t.Parallel()

	for _, kind := range []byte{tar.TypeDir, tar.TypeSymlink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()

			member := &tar.Header{
				Name: "special", Typeflag: kind, Mode: 0o6755, Uid: 12, Gid: 34,
				ModTime: time.Unix(42, 0), Linkname: "é", Devmajor: 5, Devminor: 1,
			}
			types := map[byte]string{
				tar.TypeDir: "directory", tar.TypeSymlink: "symlink", tar.TypeChar: "character special",
				tar.TypeBlock: "block special", tar.TypeFifo: "FIFO",
			}
			output := `debugfs: stat "/special"` + "\nInode: 15 Type: " + types[kind] + " Mode: 6755\n" +
				"User: 12 Group: 34 Size: 2\n mtime: 0x0000002a\nDevice major/minor number: 05:01\n"

			stats, err := parseStats(output)
			if err != nil {
				t.Fatal(err)
			}

			if err := check(member, stats["/special"], stats); err != nil {
				t.Fatal(err)
			}

			switch kind {
			case tar.TypeSymlink:
				member.Linkname = "x"
			case tar.TypeChar, tar.TypeBlock:
				member.Devminor++
			default:
				member.Mode = 0o755
			}

			if err := check(member, stats["/special"], stats); err == nil {
				t.Fatal("accepted changed special metadata")
			}
		})
	}
}

func TestVerifyTarWithDebugfs(t *testing.T) {
	const stat = "Inode: 15 Type: regular Mode: 0644\\nUser: 0 Group: 0 Size: 0\\n mtime: 0x0000002a\\n"

	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	tool := "#!/bin/sh\nset -eu\n" +
		"while read -r line; do\n" +
		"printf 'debugfs: %s\\n' \"$line\"\n" +
		"printf '" + stat + "'\n" +
		"done\n"
	if err := os.WriteFile(filepath.Join(dir, "debugfs"), []byte(tool), 0o755); err != nil {
		t.Fatal(err)
	}

	name := filepath.Join(dir, "rootfs.tar")

	file, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}

	writer := tar.NewWriter(file)

	for _, name := range []string{"./etc/machine-id", "etc/hostname", "etc/resolv.conf"} {
		data := ""

		if err := writer.WriteHeader(&tar.Header{
			Name: name, Typeflag: tar.TypeReg, Mode: 0o644, ModTime: time.Unix(42, 0), Size: int64(len(data)),
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := writer.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	if err := Verify(name, "unused.ext4"); err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{"machine-id", "hostname", "resolv.conf"} {
		for _, replacement := range []struct{ from, to string }{
			{"Type: regular", "Type: symlink"},
			{"Size: 0", "Size: 1"},
		} {
			invalid := strings.Replace(stat, replacement.from, replacement.to, 1)

			changed := strings.Replace(tool, "\"$line\"\n", "\"$line\"\n"+
				"case \"$line\" in *"+target+"*) printf '"+invalid+"'; continue;; esac\n", 1)
			if err := os.WriteFile(filepath.Join(dir, "debugfs"), []byte(changed), 0o755); err != nil {
				t.Fatal(err)
			}

			if err := Verify(name, "unused.ext4"); err == nil ||
				!strings.Contains(err.Error(), "/etc/"+target+": must be an empty regular file") {
				t.Fatalf("accepted unsafe %s (%s): %v", target, replacement.to, err)
			}
		}
	}

	if err := os.WriteFile(filepath.Join(dir, "debugfs"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := Verify(name, "unused.ext4"); err == nil {
		t.Fatal("ignored debugfs failure")
	}
}

func TestHardlinkIdentity(t *testing.T) {
	t.Parallel()

	stats, err := parseStats(statFixture)
	if err != nil {
		t.Fatal(err)
	}

	member := &tar.Header{Name: "link", Typeflag: tar.TypeLink, Linkname: "./file"}
	if err := check(member, stats["/link"], stats); err != nil {
		t.Fatal(err)
	}

	member.Linkname = "missing"
	if err := check(member, stats["/link"], stats); err == nil {
		t.Fatal("accepted missing hardlink target")
	}
}

func TestRejectInvalidDebugfsEncoding(t *testing.T) {
	t.Parallel()

	if _, err := parseStats("debugfs: stat \"/\xff\"\nInode: 1 Type: regular Mode: 0644\n"); err == nil {
		t.Fatal("accepted invalid UTF-8 debugfs output")
	}
}
