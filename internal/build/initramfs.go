// Package build assembles sbxr runtime artifacts.
package build

import (
	"bytes"
	"fmt"
)

// Initramfs creates a Linux newc archive without creating device nodes on the host.
func Initramfs(guest []byte) []byte {
	var archive bytes.Buffer

	align := func() {
		for archive.Len()%4 != 0 {
			archive.WriteByte(0)
		}
	}

	inode := 0

	// Field order: https://docs.kernel.org/driver-api/early-userspace/buffer-format.html
	add := func(name string, mode, major, minor int, data []byte) {
		inode++

		archive.WriteString("070701")

		for _, field := range []int{inode, mode, 0, 0, 1, 0, len(data), 0, 0, major, minor, len(name) + 1, 0} {
			fmt.Fprintf(&archive, "%08x", field)
		}

		archive.WriteString(name)
		archive.WriteByte(0)
		align()
		archive.Write(data)
		align()
	}

	for _, dir := range []string{"dev", "proc", "sys", "run", "rootfs"} {
		add(dir, 0o040755, 0, 0, nil)
	}

	add("dev/console", 0o020600, 5, 1, nil)
	add("dev/null", 0o020666, 1, 3, nil)
	add("init", 0o100755, 0, 0, guest)
	add("TRAILER!!!", 0, 0, 0, nil)

	return archive.Bytes()
}
