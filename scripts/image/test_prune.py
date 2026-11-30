import os
import tempfile
import unittest
from pathlib import Path

from prune import prune


class PruneTest(unittest.TestCase):
    def test_only_old_completed_entries_inside_cache(self):
        with tempfile.TemporaryDirectory() as temp:
            home = Path(temp)
            root = home / "sbxr/deps/image"
            entries = [root / f"{n:032x}" for n in range(8)]
            for n, entry in enumerate(entries):
                arch = entry / "linux-amd64"
                arch.mkdir(parents=True)
                (arch / "SHA256SUMS").touch()
                os.utime(entry, (n, n))
            os.utime(entries[-1], None)
            outside = home / "outside"
            outside.mkdir()
            (root / ("a" * 32)).symlink_to(outside)
            (root / ("b" * 32)).mkdir()
            (root / "unrelated").mkdir()
            prune(home, outside)
            self.assertTrue(all(entry.exists() for entry in entries))
            prune(home, entries[0])
            self.assertEqual([p.exists() for p in entries], [True, False, False, False, True, True, True, True])
            self.assertTrue((root / ("a" * 32)).is_symlink())
            self.assertTrue((root / ("b" * 32)).is_dir())
            self.assertTrue((root / "unrelated").is_dir())
            self.assertTrue(outside.is_dir())
