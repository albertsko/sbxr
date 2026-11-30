"""Build the sbxr initramfs as a reproducible, uncompressed newc cpio archive.

The archive holds static BusyBox with one symlink per applet and /init.
Every entry is owned by 0:0, has mtime --epoch, and the archive lists entries in sorted order.
"""

import argparse
import struct
import subprocess
import sys
from pathlib import Path

S_IFDIR, S_IFREG, S_IFLNK, S_IFCHR = 0o040000, 0o100000, 0o120000, 0o020000


class BuildError(Exception):
    pass


def is_static_elf(data):
    if data[:4] != b"\x7fELF" or data[4] != 2:
        return False
    phoff, phentsize, phnum = struct.unpack_from("<Q", data, 32)[0], *struct.unpack_from("<HH", data, 54)
    for i in range(phnum):
        if struct.unpack_from("<I", data, phoff + i * phentsize)[0] == 3:  # PT_INTERP
            return False
    return True


def busybox_applets(busybox):
    result = subprocess.run([str(busybox), "--list"], capture_output=True, text=True, check=True)
    return sorted(set(result.stdout.split()))


class Archive:
    def __init__(self, epoch):
        self.epoch = epoch
        self.entries = {}

    def dir(self, name):
        self.entries[name] = (S_IFDIR | 0o755, b"", 0)

    def file(self, name, data, mode):
        self.entries[name] = (S_IFREG | mode, data, 0)

    def symlink(self, name, target):
        self.entries[name] = (S_IFLNK | 0o777, target.encode(), 0)

    def char(self, name, mode, major, minor):
        self.entries[name] = (S_IFCHR | mode, b"", (major, minor))

    def add_parents(self):
        for name in list(self.entries):
            parent = Path(name).parent
            while str(parent) != ".":
                self.entries.setdefault(str(parent), (S_IFDIR | 0o755, b"", 0))
                parent = parent.parent

    def write(self, out):
        self.add_parents()
        buf = bytearray()
        for ino, name in enumerate(sorted(self.entries), start=1):
            mode, data, rdev = self.entries[name]
            major, minor = rdev if rdev else (0, 0)
            self.record(buf, ino, name, mode, data, major, minor)
        self.record(buf, 0, "TRAILER!!!", 0, b"", 0, 0)
        out.write_bytes(bytes(buf))

    def record(self, buf, ino, name, mode, data, major, minor):
        path = name.encode() + b"\0"
        nlink = 2 if mode & 0o170000 == S_IFDIR else 1
        fields = [ino, mode, 0, 0, nlink, self.epoch, len(data), 0, 0, major, minor, len(path), 0]
        buf += b"070701" + "".join(f"{field:08x}" for field in fields).encode() + path
        buf += b"\0" * (-len(buf) % 4)
        buf += data
        buf += b"\0" * (-len(buf) % 4)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--busybox", type=Path, required=True)
    parser.add_argument("--init", type=Path, required=True)
    parser.add_argument("--epoch", type=int, required=True)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()

    try:
        busybox = args.busybox.read_bytes()
        if not is_static_elf(busybox):
            raise BuildError(f"{args.busybox} is not a static 64-bit ELF")
    except (BuildError, OSError, subprocess.CalledProcessError) as err:
        sys.exit(f"initramfs: {err}")

    archive = Archive(args.epoch)
    for name in ["dev", "proc", "sys", "sysroot", "tmp", "run"]:
        archive.dir(name)
    archive.char("dev/console", 0o600, 5, 1)
    archive.file("bin/busybox", busybox, 0o755)
    for applet in busybox_applets(args.busybox):
        if applet != "busybox":
            archive.symlink(f"bin/{applet}", "busybox")
    archive.file("init", args.init.read_bytes(), 0o755)

    archive.write(args.out)
    print(f"initramfs: wrote {args.out.stat().st_size} bytes to {args.out}")


if __name__ == "__main__":
    main()
