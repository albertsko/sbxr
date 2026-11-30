import runpy
import struct
import unittest
from pathlib import Path

validate = runpy.run_path(str(Path(__file__).with_name("validate-kernel.py")))["validate"]
MIB = 1 << 20


def image():
    data = bytearray(128)
    data[56:60] = b"ARM\x64"
    struct.pack_into("<QQQ", data, 8, 0, 4096, 2)
    return data


def elf():
    data = bytearray(192)
    data[:7] = b"\x7fELF\x02\x01\x01"
    struct.pack_into("<HHIQQ", data, 16, 2, 62, 1, 16 * MIB, 64)
    struct.pack_into("<HHH", data, 52, 64, 56, 1)
    struct.pack_into("<IIQQQQQQ", data, 64, 1, 5, 176, 0xFFFFFFFF81000000,
                     16 * MIB, 16, 4096, 1)
    return data


class LoadRanges(unittest.TestCase):
    def test_arm(self):
        validate("arm64", image(), 512 * MIB, MIB)
        for offset, value in ((8, 4096), (16, 16), (16, 510 * MIB), (24, 3), (56, 0)):
            data = image()
            struct.pack_into("<Q", data, offset, value)
            with self.subTest(offset=offset, value=value), self.assertRaises(ValueError):
                validate("arm64", data, 512 * MIB, MIB)

    def test_elf(self):
        validate("amd64", elf(), 512 * MIB, MIB)
        for offset, value in ((24, 0xFFFFFFFF81000000), (24, 16 * MIB + 16),
                              (72, 177), (88, 0), (104, 512 * MIB), (112, 3)):
            data = elf()
            struct.pack_into("<Q", data, offset, value)
            with self.subTest(offset=offset, value=value), self.assertRaises(ValueError):
                validate("amd64", data, 512 * MIB, MIB)

    def test_elf_overlap(self):
        data = elf()
        data[120:176] = data[64:120]
        struct.pack_into("<H", data, 56, 2)
        with self.assertRaisesRegex(ValueError, "overlapping"):
            validate("amd64", data, 512 * MIB, MIB)

    def test_init_text_in_rw_load(self):
        # Both Ubuntu 7.0.0-44 and vanilla 6.18.65 place startup_64 here.
        data = elf() + bytearray(224)
        struct.pack_into("<I", data, 68, 6)
        struct.pack_into("<Q", data, 40, 192)
        struct.pack_into("<HHH", data, 58, 64, 3, 1)
        struct.pack_into("<IIQQQQ", data, 256, 0, 3, 0, 0, 384, 12)
        data[384:396] = b"\0.init.text\0"
        struct.pack_into("<IIQQQQ", data, 320, 1, 1, 6, 0xFFFFFFFF81000000, 176, 16)
        validate("amd64", data, 512 * MIB, MIB)
        for offset, fmt, value in ((324, "I", 8), (328, "Q", 3), (328, "Q", 7),
                                    (336, "Q", 0), (344, "Q", 175), (352, "Q", 17),
                                    (58, "H", 0), (384+1, "B", ord("x"))):
            bad = bytearray(data)
            struct.pack_into("<" + fmt, bad, offset, value)
            with self.subTest(offset=offset, value=value), self.assertRaises(ValueError):
                validate("amd64", bad, 512 * MIB, MIB)
