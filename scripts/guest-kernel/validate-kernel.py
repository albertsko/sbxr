"""Validate physical load ranges for libkrun's direct, non-confidential loader."""

import argparse
import struct
from pathlib import Path

MIB = 1 << 20


def require(condition, message):
    if not condition:
        raise ValueError(message)


def init_text_entry(data, file_offset, virtual_entry, segment_offset, segment_filesz):
    # Linux 6.18 arch/x86/kernel/head_64.S puts startup_64 in __INIT.
    # arch/x86/kernel/vmlinux.lds.S places INIT_TEXT_SECTION after :data.
    # This PROGBITS section is AX even when the enclosing PT_LOAD is RW.
    shoff, = struct.unpack_from("<Q", data, 40)
    entsize, count, strings = struct.unpack_from("<HHH", data, 58)
    if entsize != 64 or not (0 < strings < count) or shoff < 64:
        return False
    if shoff + count * entsize > len(data):
        return False
    sections = [struct.unpack_from("<IIQQQQ", data, shoff + i * entsize) for i in range(count)]
    _, kind, _, _, offset, size = sections[strings]
    if kind != 3 or offset + size > len(data):
        return False
    names = data[offset:offset + size]
    for name, kind, flags, va, offset, size in sections:
        if not names.startswith(b".init.text\0", name) or kind != 1 or flags & 7 != 6:
            continue
        if not segment_offset <= offset <= file_offset < offset + size <= segment_offset + segment_filesz:
            continue
        if virtual_entry == va + file_offset - offset:
            return True
    return False


def validate(arch, data, ram, initrd):
    require(0 < ram < 1 << 64 and 0 <= initrd < ram, "invalid guest layout")
    if arch == "arm64":
        require(len(data) >= 64 and data[56:60] == b"ARM\x64", "not an arm64 Image")
        offset, size, flags = struct.unpack_from("<QQQ", data, 8)
        require(offset == 0, "direct loader requires zero text offset")
        require(flags & 7 == 2, "Image must be little-endian with 4 KiB pages")
        # The arm64 effective image size includes NOBITS data not in the file.
        require(64 <= len(data) <= size, "invalid Image file/effective size")
        require(size <= ram - 2 * MIB - initrd, "Image overlaps initrd or FDT")
        return

    require(arch == "amd64", "unknown architecture")
    require(len(data) >= 64 and data[:7] == b"\x7fELF\x02\x01\x01", "not ELF64 LE")
    kind, machine, version, entry, phoff = struct.unpack_from("<HHIQQ", data, 16)
    ehsize, entsize, count = struct.unpack_from("<HHH", data, 52)
    require((kind, machine, version) == (2, 62, 1), "not an amd64 executable")
    require(ehsize == 64 and entsize == 56 and phoff >= ehsize, "invalid ELF header")
    require(0 < count < 65535 and phoff + count * entsize <= len(data), "bad PHDR table")
    # libkrun places initrd immediately below low RAM's end (768 MiB PCI gap).
    ceiling = min(ram, (4096 - 768) * MIB) - initrd
    ranges = []
    executable_entry = False
    for i in range(count):
        kind, flags, offset, va, pa, fs, ms, align = struct.unpack_from(
            "<IIQQQQQQ", data, phoff + i * entsize
        )
        if kind != 1:
            continue
        require(fs <= ms and offset + fs <= len(data), "invalid PT_LOAD file bounds")
        require(va + ms <= 1 << 64, "PT_LOAD virtual address overflow")
        require(align < 2 or (align & (align - 1) == 0 and (va - offset) % align == 0),
                "invalid PT_LOAD alignment")
        require(MIB <= pa <= pa + ms <= ceiling, "PT_LOAD outside free guest RAM")
        if ms:
            ranges.append((pa, pa + ms))
        if pa <= entry < pa + fs:
            delta = entry - pa
            executable_entry |= bool(flags & 1) or init_text_entry(
                data, offset + delta, va + delta, offset, fs
            )
    ranges.sort()
    require(all(a[1] <= b[0] for a, b in zip(ranges, ranges[1:])), "overlapping PT_LOAD")
    require(executable_entry, "physical entry not in executable loaded bytes")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("arch", choices=["arm64", "amd64"])
    parser.add_argument("kernel", type=Path)
    parser.add_argument("--ram-bytes", type=int, default=512 * MIB)
    parser.add_argument("--initrd-bytes", type=int, default=32 * MIB)
    args = parser.parse_args()
    try:
        validate(args.arch, args.kernel.read_bytes(), args.ram_bytes, args.initrd_bytes)
    except ValueError as exc:
        parser.exit(1, f"{args.kernel}: {exc}\n")
