import json
import struct
import tempfile
import unittest
from pathlib import Path

import kernel


class KernelEvidenceTest(unittest.TestCase):
    def test_only_load_segments_count(self):
        header = bytearray(64)
        header[:6] = b"\x7fELF\x02\x01"
        struct.pack_into("<Q", header, 32, len(header))
        struct.pack_into("<HH", header, 54, 56, 3)
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "kernel"
            path.write_bytes(header + b"".join(
                struct.pack("<IIQQQQQQ", kind, 0, 0, 0, 0, filesz, memsz, 0)
                for kind, filesz, memsz in [(1, 10, 12), (4, 2, 2), (1, 5, 5)]
            ))
            self.assertEqual(kernel.load_totals(path), {"file_bytes": 15, "memory_bytes": 17})

    def test_missing_archive_not_comparable(self):
        with tempfile.TemporaryDirectory() as folder:
            run = Path(folder)
            for name, value in {
                "manifest": {},
                "kernel": {"archive": None},
                "receipt": {"recipe": "paired", "exit_status": 0, "host_condition": "quiet"},
                "stage5-measurements": {"limit_enforced": True, "stage": "complete",
                                        "measurement_error": False, "pairs": []},
            }.items():
                (run / (name + ".json")).write_text(json.dumps(value))
            with self.assertRaisesRegex(ValueError, "incomplete"):
                kernel.evidence(run)
