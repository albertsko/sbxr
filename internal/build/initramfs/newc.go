// Package initramfs writes reproducible boot archives.
package initramfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

// Write builds an uncompressed newc archive using the static BusyBox applet list.
func Write(w io.Writer, busybox, init string, epoch int64) error {
	data, err := os.ReadFile(busybox)
	if err != nil {
		return fmt.Errorf("read busybox: %w", err)
	}

	if !staticELF(data) {
		return fmt.Errorf("%s is not a static 64-bit ELF", busybox)
	}

	output, err := exec.CommandContext(context.Background(), busybox, "--list").Output()
	if err != nil {
		return fmt.Errorf("list busybox applets: %w", err)
	}

	if !utf8.Valid(output) {
		return fmt.Errorf("invalid UTF-8 applet list")
	}

	script, err := os.ReadFile(init)
	if err != nil {
		return fmt.Errorf("read init: %w", err)
	}

	return writeArchive(w, data, script, strings.Fields(string(output)), epoch)
}

func staticELF(data []byte) bool {
	if len(data) < 64 || string(data[:5]) != "\x7fELF\x02" {
		return false
	}

	offset := binary.LittleEndian.Uint64(data[32:40])
	size := uint64(binary.LittleEndian.Uint16(data[54:56]))

	count := uint64(binary.LittleEndian.Uint16(data[56:58]))
	for range count {
		if offset > uint64(len(data))-4 || binary.LittleEndian.Uint32(data[offset:offset+4]) == 3 {
			return false
		}

		offset += size
	}

	return true
}

type entry struct {
	mode  int
	data  []byte
	major int
	minor int
}

func writeArchive(w io.Writer, busybox, init []byte, applets []string, epoch int64) error {
	entries := make(map[string]entry)
	for _, name := range []string{"dev", "proc", "sys", "sysroot", "tmp", "run", "bin"} {
		entries[name] = entry{mode: 0o40755, data: nil, major: 0, minor: 0}
	}

	entries["dev/console"] = entry{mode: 0o20600, data: nil, major: 5, minor: 1}
	entries["bin/busybox"] = entry{mode: 0o100755, data: busybox, major: 0, minor: 0}
	entries["init"] = entry{mode: 0o100755, data: init, major: 0, minor: 0}

	for _, applet := range applets {
		if applet != "busybox" {
			entries["bin/"+applet] = entry{mode: 0o120777, data: []byte("busybox"), major: 0, minor: 0}
		}
	}

	for name := range maps.Clone(entries) {
		for parent := path.Dir(name); parent != "." && parent != "/"; parent = path.Dir(parent) {
			if _, found := entries[parent]; !found {
				entries[parent] = entry{mode: 0o40755, data: nil, major: 0, minor: 0}
			}
		}
	}

	var buffer bytes.Buffer
	for i, name := range slices.Sorted(maps.Keys(entries)) {
		record(&buffer, i+1, name, entries[name], epoch)
	}

	record(&buffer, 0, "TRAILER!!!", entry{}, epoch)

	if _, err := w.Write(buffer.Bytes()); err != nil {
		return fmt.Errorf("write archive: %w", err)
	}

	return nil
}

func record(buffer *bytes.Buffer, inode int, name string, item entry, epoch int64) {
	links := 1
	if item.mode&0o170000 == 0o40000 {
		links = 2
	}

	buffer.WriteString("070701")

	for _, field := range []int64{
		int64(inode), int64(item.mode), 0, 0, int64(links), epoch, int64(len(item.data)),
		0, 0, int64(item.major), int64(item.minor), int64(len(name) + 1), 0,
	} {
		fmt.Fprintf(buffer, "%08x", field)
	}

	buffer.WriteString(name)
	buffer.WriteByte(0)

	for buffer.Len()%4 != 0 {
		buffer.WriteByte(0)
	}

	buffer.Write(item.data)

	for buffer.Len()%4 != 0 {
		buffer.WriteByte(0)
	}
}
