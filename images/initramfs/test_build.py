"""Check the newc boot contract without executing a guest binary."""

from pathlib import Path
import runpy
import tempfile
import unittest
from unittest.mock import patch


def records(data):
    offset = 0
    while True:
        if data[offset:offset + 6] != b"070701":
            raise ValueError("invalid newc magic")
        fields = [int(data[i:i + 8], 16) for i in range(offset + 6, offset + 110, 8)]
        start = offset + 110
        name = data[start:start + fields[11] - 1].decode()
        if name == "TRAILER!!!":
            return
        start = (start + fields[11] + 3) & ~3
        yield name, fields, data[start:start + fields[6]]
        offset = (start + fields[6] + 3) & ~3


class Initramfs(unittest.TestCase):
    def test_module_free_reproducible_archive(self):
        main = runpy.run_path(str(Path(__file__).with_name("build.py")))["main"]
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            busybox = root / "busybox"
            busybox.write_bytes(b"\x7fELF\x02" + bytes(59))
            init = Path(__file__).with_name("init")
            out = root / "initramfs.cpio"
            args = ["build", "--busybox", str(busybox), "--init", str(init), "--epoch", "42", "--out", str(out)]
            with patch("sys.argv", args), patch.dict(main.__globals__, busybox_applets=lambda _: ["sh"]):
                main()
                first = out.read_bytes()
                main()
                self.assertEqual(first, out.read_bytes())

        entries = {name: (fields, payload) for name, fields, payload in records(first)}
        self.assertFalse(any(name.startswith("lib/modules") for name in entries))
        self.assertEqual(entries["init"][1], init.read_bytes())
        self.assertEqual(entries["bin/sh"][1], b"busybox")
        self.assertEqual(entries["dev/console"][0][9:11], [5, 1])
        self.assertTrue(all(fields[2:4] == [0, 0] and fields[5] == 42 for fields, _ in entries.values()))


if __name__ == "__main__":
    unittest.main()
