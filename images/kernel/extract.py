"""Convert an Ubuntu vmlinuz into the format libkrun's krun_set_kernel loads.

arm64: PE stub -> `.linux` section -> EFI zboot -> zstd -> raw Image (KRUN_KERNEL_FORMAT_RAW).
amd64: bzImage -> zstd payload -> ELF vmlinux (KRUN_KERNEL_FORMAT_ELF).

Every offset comes from a header and is bounds-checked; nothing is found by scanning for magic bytes.
"""

import argparse
import struct
import subprocess
import sys
from pathlib import Path

ZSTD_MAGIC = b"\x28\xb5\x2f\xfd"


class FormatError(Exception):
    pass


def u16(data, offset):
    return struct.unpack_from("<H", data, offset)[0]


def u32(data, offset):
    return struct.unpack_from("<I", data, offset)[0]


def u64(data, offset):
    return struct.unpack_from("<Q", data, offset)[0]


def span(data, offset, size, what):
    if offset < 0 or size <= 0 or offset + size > len(data):
        raise FormatError(f"{what}: range {offset}+{size} is outside {len(data)} bytes")
    return data[offset : offset + size]


def zstd_decompress(payload, what):
    if payload[:4] != ZSTD_MAGIC:
        raise FormatError(f"{what}: payload is not a zstd frame")
    result = subprocess.run(["zstd", "-d", "-c", "-q"], input=payload, capture_output=True, check=False)
    if result.returncode != 0:
        raise FormatError(f"{what}: zstd failed: {result.stderr.decode(errors='replace').strip()}")
    return result.stdout


def pe_sections(data):
    if data[:2] != b"MZ":
        raise FormatError("PE: missing MZ header")
    pe = u32(data, 0x3C)
    if span(data, pe, 4, "PE signature") != b"PE\0\0":
        raise FormatError("PE: missing PE signature")
    count = u16(data, pe + 6)
    table = pe + 24 + u16(data, pe + 20)
    sections = {}
    for i in range(count):
        header = span(data, table + 40 * i, 40, "PE section header")
        name = header[:8].rstrip(b"\0").decode("ascii", errors="replace")
        virtual_size, _, raw_size, raw_offset = struct.unpack_from("<IIII", header, 8)
        sections[name] = span(data, raw_offset, min(virtual_size, raw_size), f"PE section {name}")
    return sections


def zboot_payload(data):
    """Return the decompressed payload of an EFI zboot image (drivers/firmware/efi/libstub/zboot-header.S)."""
    if data[:2] != b"MZ" or data[4:8] != b"zimg":
        raise FormatError("zboot: missing MZ/zimg header")
    offset, size = u32(data, 8), u32(data, 12)
    compression = data[24:56].split(b"\0", 1)[0].decode("ascii", errors="replace")
    if compression != "zstd":
        raise FormatError(f"zboot: unsupported compression {compression!r}")
    return zstd_decompress(span(data, offset, size, "zboot payload"), "zboot")


def arm64_image(vmlinuz, release):
    data = vmlinuz
    if data[4:8] != b"zimg":
        sections = pe_sections(data)
        uname = sections.get(".uname", b"").rstrip(b"\0").decode("ascii", errors="replace")
        if uname != release:
            raise FormatError(f"arm64: .uname is {uname!r}, want {release!r}")
        if ".linux" not in sections:
            raise FormatError("arm64: PE stub has no .linux section")
        data = sections[".linux"]

    image = zboot_payload(data)
    # Documentation/arch/arm64/booting.rst: magic at 56, image_size at 16, little-endian flag in bit 0 of flags at 24.
    if len(image) < 64 or image[56:60] != b"ARM\x64":
        raise FormatError("arm64: decompressed payload has no arm64 Image magic")
    if u64(image, 24) & 1:
        raise FormatError("arm64: Image is big-endian")
    if u64(image, 16) < len(image):
        raise FormatError("arm64: image_size is smaller than the file")
    if release.encode() not in image:
        raise FormatError(f"arm64: Image does not contain release {release!r}")
    return image


def amd64_vmlinux(vmlinuz, release):
    # Documentation/arch/x86/boot.rst: the setup header starts at 0x1f1.
    if len(vmlinuz) < 0x260 or vmlinuz[0x202:0x206] != b"HdrS":
        raise FormatError("amd64: missing bzImage HdrS header")
    if u16(vmlinuz, 0x206) < 0x208:
        raise FormatError("amd64: boot protocol older than 2.08 has no payload fields")
    version = vmlinuz[0x200 + u16(vmlinuz, 0x20E) :].split(b"\0", 1)[0].decode("ascii", errors="replace")
    if version.split(" ", 1)[0] != release:
        raise FormatError(f"amd64: kernel_version is {version!r}, want {release!r}")

    setup_sects = vmlinuz[0x1F1] or 4
    protected_mode = (setup_sects + 1) * 512
    offset, length = u32(vmlinuz, 0x248), u32(vmlinuz, 0x24C)
    payload = span(vmlinuz, protected_mode + offset, length, "bzImage payload")
    # arch/x86/boot/compressed appends the decompressed size as 4 little-endian bytes.
    expected = u32(payload, len(payload) - 4)
    elf = zstd_decompress(payload[:-4], "bzImage")
    if len(elf) != expected:
        raise FormatError(f"amd64: decompressed {len(elf)} bytes, header says {expected}")

    if elf[:4] != b"\x7fELF" or elf[4] != 2 or elf[5] != 1:
        raise FormatError("amd64: payload is not a 64-bit little-endian ELF")
    e_type, e_machine = u16(elf, 16), u16(elf, 18)
    if e_type != 2 or e_machine != 62:
        raise FormatError(f"amd64: ELF type {e_type} machine {e_machine}, want EXEC x86-64")
    phoff, phentsize, phnum = u64(elf, 32), u16(elf, 54), u16(elf, 56)
    loads = 0
    for i in range(phnum):
        header = span(elf, phoff + i * phentsize, phentsize, "ELF program header")
        p_type, _, p_offset, _, _, p_filesz = struct.unpack_from("<IIQQQQ", header)
        if p_type == 1:
            span(elf, p_offset, p_filesz, "ELF PT_LOAD segment")
            loads += 1
    if loads == 0:
        raise FormatError("amd64: ELF has no PT_LOAD segments")
    return elf


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("arch", choices=["arm64", "amd64"])
    parser.add_argument("vmlinuz", type=Path)
    parser.add_argument("out", type=Path)
    args = parser.parse_args()

    release = args.vmlinuz.name.removeprefix("vmlinuz-")
    convert = arm64_image if args.arch == "arm64" else amd64_vmlinux
    try:
        kernel = convert(args.vmlinuz.read_bytes(), release)
    except (FormatError, struct.error) as err:
        sys.exit(f"extract: {args.vmlinuz}: {err}")

    args.out.write_bytes(kernel)
    print(f"extract: {args.arch} {release}: wrote {len(kernel)} bytes to {args.out}")


if __name__ == "__main__":
    main()
