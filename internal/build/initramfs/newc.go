// Package initramfs writes reproducible boot archives.
package initramfs

import (
	"bytes"
	"debug/elf"
	"fmt"
	"io"
	"os"
)

// Write builds a reproducible archive containing static guest executables and early boot devices.
func Write(w io.Writer, init, crun, mke2fs string, rootsPEM []byte) error {
	var (
		buffer  bytes.Buffer
		machine elf.Machine
	)

	for i, member := range []struct{ name, path string }{{"init", init}, {"crun", crun}, {"mke2fs", mke2fs}} {
		data, err := os.ReadFile(member.path)
		if err != nil {
			return fmt.Errorf("read %s: %w", member.name, err)
		}

		toolMachine, valid := staticELF(data)
		if !valid {
			return fmt.Errorf("%s is not a static 64-bit ELF", member.path)
		}

		if machine != elf.EM_NONE && toolMachine != machine {
			return fmt.Errorf("%s architecture differs from init", member.name)
		}

		machine = toolMachine

		record(&buffer, i+1, member.name, 0o100755, 0, 0, data)
	}

	record(&buffer, 4, "dev", 0o040755, 0, 0, nil)
	record(&buffer, 5, "dev/console", 0o020600, 5, 1, nil)
	record(&buffer, 6, "dev/null", 0o020666, 1, 3, nil)
	record(&buffer, 7, "mozilla.pem", 0o100444, 0, 0, rootsPEM)
	record(&buffer, 0, "TRAILER!!!", 0, 0, 0, nil)

	if _, err := w.Write(buffer.Bytes()); err != nil {
		return fmt.Errorf("write archive: %w", err)
	}

	return nil
}

func staticELF(data []byte) (elf.Machine, bool) {
	file, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return elf.EM_NONE, false
	}

	if file.Class != elf.ELFCLASS64 || file.Data != elf.ELFDATA2LSB || file.Type != elf.ET_EXEC ||
		(file.Machine != elf.EM_AARCH64 && file.Machine != elf.EM_X86_64) || len(file.Progs) == 0 {
		return elf.EM_NONE, false
	}

	executableEntry := false

	for _, program := range file.Progs {
		if program.Type == elf.PT_INTERP || program.Type == elf.PT_DYNAMIC {
			return elf.EM_NONE, false
		}

		if program.Off > uint64(len(data)) || program.Filesz > uint64(len(data))-program.Off {
			return elf.EM_NONE, false
		}

		if program.Type == elf.PT_LOAD && program.Flags&elf.PF_X != 0 && file.Entry >= program.Vaddr &&
			file.Entry-program.Vaddr < program.Filesz && program.Filesz <= program.Memsz {
			executableEntry = true
		}
	}

	return file.Machine, executableEntry
}

func record(buffer *bytes.Buffer, inode int, name string, mode, major, minor int, data []byte) {
	links := 1
	if mode&0o170000 == 0o040000 {
		links = 2
	}

	buffer.WriteString("070701")

	for _, field := range []int64{
		int64(inode), int64(mode), 0, 0, int64(links), 0, int64(len(data)),
		0, 0, int64(major), int64(minor), int64(len(name) + 1), 0,
	} {
		fmt.Fprintf(buffer, "%08x", field)
	}

	buffer.WriteString(name)
	buffer.WriteByte(0)

	for buffer.Len()%4 != 0 {
		buffer.WriteByte(0)
	}

	buffer.Write(data)

	for buffer.Len()%4 != 0 {
		buffer.WriteByte(0)
	}
}
