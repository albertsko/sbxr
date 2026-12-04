// Package rootfs verifies ext4 metadata against its source tar.
package rootfs

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

type metadata map[string]string

const regular = "regular"

// Verify compares each tar member with debugfs metadata from the ext4 image.
func Verify(tarPath, imagePath string) error {
	members, err := readMembers(tarPath)
	if err != nil {
		return err
	}

	var script strings.Builder

	for _, member := range members {
		name := ext4Path(member.Name)
		if !utf8.ValidString(name) || strings.ContainsAny(name, "\"\r\n\x00") {
			return fmt.Errorf("unsafe debugfs path: %q", name)
		}

		fmt.Fprintf(&script, "stat \"%s\"\n", name)
	}

	output, err := debugfs(imagePath, script.String(), "-f", "-")
	if err != nil {
		return err
	}

	stats, err := parseStats(output)
	if err != nil {
		return err
	}

	var failures []error

	for _, member := range members {
		if err := check(member, stats[ext4Path(member.Name)], stats); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", member.Name, err))
		}
	}

	machine := stats["/etc/machine-id"]
	if machine["type"] != regular || machine["size"] != "0" {
		failures = append(failures, errors.New("/etc/machine-id: must be an empty regular file"))
	}

	hostname, err := debugfs(imagePath, "", "-R", `cat "/etc/hostname"`)
	if err != nil {
		return err
	}

	if stats["/etc/hostname"]["type"] != regular || hostname != "sbxr\n" {
		failures = append(failures, errors.New("/etc/hostname: must contain the dot-free name sbxr"))
	}

	return errors.Join(failures...)
}

func readMembers(name string) ([]*tar.Header, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open rootfs tar: %w", err)
	}
	defer func() { _ = file.Close() }()

	reader := tar.NewReader(file)

	var members []*tar.Header

	for {
		member, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return members, nil
		}

		if err != nil {
			return nil, fmt.Errorf("read rootfs tar: %w", err)
		}

		members = append(members, member)
	}
}

func debugfs(image, input string, args ...string) (string, error) {
	// Only read-only stat and cat requests are passed to debugfs.
	command := exec.CommandContext(context.Background(), "debugfs", append(args, image)...) //nolint:gosec // No shell.
	command.Env = append(os.Environ(), "DEBUGFS_PAGER=__none__")
	command.Stdin = strings.NewReader(input)

	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("debugfs: %w", err)
	}

	return string(output), nil
}

func ext4Path(name string) string {
	return "/" + strings.TrimRight(strings.TrimPrefix(name, "./"), "/")
}

func parseStats(output string) (map[string]metadata, error) {
	if !utf8.ValidString(output) {
		return nil, errors.New("invalid UTF-8 debugfs output")
	}

	stats := make(map[string]metadata)

	var current metadata

	patterns := []struct {
		expression *regexp.Regexp
		keys       []string
		bases      []int
	}{
		{
			regexp.MustCompile(`^Inode: (\d+)\s+Type: (.+?)\s+Mode:\s+(\d+)`),
			[]string{"inode", "type", "mode"},
			[]int{10, 0, 8},
		},
		{
			regexp.MustCompile(`^User:\s+(\d+)\s+Group:\s+(\d+).*Size: (\d+)`),
			[]string{"uid", "gid", "size"},
			[]int{10, 10, 10},
		},
		{regexp.MustCompile(`^ mtime: 0x([0-9a-f]+)`), []string{"mtime"}, []int{16}},
		{
			regexp.MustCompile(`Device major/minor number: ([0-9a-f]+):([0-9a-f]+)`),
			[]string{"major", "minor"},
			[]int{16, 16},
		},
	}
	xattr := regexp.MustCompile(`^  (\S+) \((\d+)\)`)

	for line := range strings.SplitSeq(output, "\n") {
		if name, found := strings.CutPrefix(line, "debugfs: stat "); found {
			current = make(metadata)
			stats[strings.Trim(name, `"`)] = current

			continue
		}

		if current == nil {
			continue
		}

		for _, pattern := range patterns {
			match := pattern.expression.FindStringSubmatch(line)
			if match == nil {
				continue
			}

			for i, key := range pattern.keys {
				value := match[i+1]
				if base := pattern.bases[i]; base != 0 {
					number, err := strconv.ParseUint(value, base, 64)
					if err != nil {
						return nil, fmt.Errorf("invalid debugfs %s: %w", key, err)
					}

					value = strconv.FormatUint(number, 10)
				}

				current[key] = value
			}
		}

		if match := xattr.FindStringSubmatch(line); match != nil {
			current["xattr."+match[1]] = match[2]
		}
	}

	return stats, nil
}

func check(member *tar.Header, stat metadata, stats map[string]metadata) error {
	if stat["inode"] == "" {
		return errors.New("missing from ext4")
	}

	if member.Typeflag == tar.TypeLink {
		target := stats[ext4Path(member.Linkname)]
		if target["inode"] != stat["inode"] {
			return fmt.Errorf("hardlink does not share the inode of %s", member.Linkname)
		}

		return nil
	}

	types := map[byte]string{
		tar.TypeReg: regular, tar.TypeDir: "directory", tar.TypeSymlink: "symlink",
		tar.TypeChar: "character special", tar.TypeBlock: "block special", tar.TypeFifo: "FIFO",
	}

	kind, found := types[member.Typeflag]
	if !found {
		return fmt.Errorf("unexpected tar type %d", member.Typeflag)
	}

	want := metadata{
		"type": kind, "mode": strconv.FormatInt(member.Mode&0o7777, 10),
		"uid": strconv.Itoa(member.Uid), "gid": strconv.Itoa(member.Gid),
		"mtime": strconv.FormatInt(member.ModTime.Unix(), 10),
	}
	if member.Typeflag == tar.TypeReg {
		want["size"] = strconv.FormatInt(member.Size, 10)
	}

	if member.Typeflag == tar.TypeSymlink {
		want["size"] = strconv.Itoa(len(member.Linkname))
	}

	if member.Typeflag == tar.TypeChar || member.Typeflag == tar.TypeBlock {
		want["major"] = strconv.FormatInt(member.Devmajor, 10)
		want["minor"] = strconv.FormatInt(member.Devminor, 10)
	}

	for key, value := range want {
		if stat[key] != value {
			return fmt.Errorf("%s %q != %q", key, stat[key], value)
		}
	}

	wantXattrs := make(map[string]string)

	for key, value := range member.PAXRecords {
		if name, found := strings.CutPrefix(key, "SCHILY.xattr."); found {
			wantXattrs[name] = strconv.Itoa(len(value))
		}
	}

	gotXattrs := make(map[string]string)

	for key, value := range stat {
		if name, found := strings.CutPrefix(key, "xattr."); found {
			gotXattrs[name] = value
		}
	}

	if !maps.Equal(wantXattrs, gotXattrs) {
		return errors.New("extended attributes differ")
	}

	return nil
}
