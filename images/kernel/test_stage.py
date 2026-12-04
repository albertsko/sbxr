"""Exercise both consumer validators and the archive boundary without a kernel build."""

import hashlib
import io
import json
from pathlib import Path
import runpy
import struct
import subprocess
import tarfile
import tempfile
import unittest

stage = runpy.run_path(str(Path(__file__).with_name("stage.py")))


class KernelArchive(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(temp.cleanup)
        cls.tool = str(Path(temp.name) / "sbxr-build")
        subprocess.run(["go", "build", "-o", cls.tool, "./cmd/sbxr-build"], cwd=stage["ROOT"], check=True)

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.archive = self.root / "archive.tar.gz"
        self.dest = self.root / "stage"
        self.builders = {"arm64": "sha256:" + "1" * 64, "amd64": "sha256:" + "2" * 64}
        self.env = {
            "SBXR_BUILD": self.tool,
            **{f"KERNEL_BUILDER_{arch.upper()}": digest for arch, digest in self.builders.items()},
            "KERNEL_VERSION": "6.18.65", "KERNEL_REVISION": "sbxr.1",
            "KERNEL_RELEASE_TAG": "guest-kernel-v6.18.65-sbxr.1", "KERNEL_EPOCH": "1",
            "KERNEL_SOURCE_SHA256": "a" * 64,
            "KERNEL_SEED_COMMIT": "b" * 40, "KERNEL_SEED_SHA256_ARM64": "c" * 64,
            "KERNEL_SOURCE_ARCHIVE_SHA256": "d" * 64,
        }
        config = stage["ROOT"] / "scripts/guest-kernel/config"
        kernel = bytearray(128)
        kernel[56:60] = b"ARM\x64"
        struct.pack_into("<QQQ", kernel, 8, 0, 4096, 2)
        self.files = dict.fromkeys(stage["MEMBERS"], b"fixture\n")
        self.files.update({"kernel": kernel, "kernel.config": b"".join(
            (config / f"{part}.config").read_bytes() for part in ("common", "arm64"))})

    def pack(self, extra=None, **changes):
        manifest = {
            "schema": 1, "arch": "arm64", "format": "raw", "release": "6.18.65-sbxr.1",
            "version": "6.18.65", "revision": "sbxr.1", "source_sha256": "a" * 64,
            "builder": "sbxr-kernel-builder@" + self.builders["arm64"],
            "seed_commit": "b" * 40, "seed_sha256": "c" * 64, "epoch": 1,
            "files": {n: hashlib.sha256(b).hexdigest() for n, b in self.files.items()},
            **changes,
        }
        with tarfile.open(self.archive, "w:gz") as tar:
            for name, data in (self.files | {"manifest.json": json.dumps(manifest).encode()}).items():
                member = tarfile.TarInfo(name)
                member.size = len(data)
                tar.addfile(member, io.BytesIO(data))
            if extra is not None:
                tar.addfile(extra)
        self.env["KERNEL_ARCHIVE_SHA256_ARM64"] = stage["digest"](self.archive)

    def consume(self):
        return stage["stage_kernel"](self.archive, self.dest, "arm64", self.env)

    def test_stage(self):
        self.pack()
        self.assertEqual(self.consume(), "6.18.65-sbxr.1")
        notice = (self.dest / "kernel-NOTICE.txt").read_text()
        self.assertIn(self.env["KERNEL_SOURCE_ARCHIVE_SHA256"], notice)
        self.assertIn("sbxr-kernel-v6.18.65-sbxr.1-source.tar.gz", notice)

    def test_reject_archive_before_parsing(self):
        self.archive.write_bytes(b"not a tar")
        self.env["KERNEL_ARCHIVE_SHA256_ARM64"] = "0" * 64
        with self.assertRaisesRegex(ValueError, "archive digest"):
            self.consume()

    def test_wrong_manifest(self):
        for changes in ({"files": {}}, {"arch": "amd64"}, {"release": "../bad"},
                        {"builder": "sbxr-kernel-builder@" + self.builders["amd64"]}):
            self.pack(**changes)
            with self.subTest(changes=changes), self.assertRaisesRegex(ValueError, "manifest"):
                self.consume()
            self.assertFalse(self.dest.exists())

    def test_native_builder_pairing(self):
        for arch, other in (("arm64", "amd64"), ("amd64", "arm64")):
            manifest = {"builder": "sbxr-kernel-builder@" + self.builders[arch]}
            with self.subTest(arch=arch):
                stage["verify_builder"](manifest, arch, self.env)
                with self.assertRaisesRegex(ValueError, "manifest builder"):
                    stage["verify_builder"](manifest, other, self.env)

    def test_bad_members(self):
        for name, kind in (("../outside", tarfile.REGTYPE), ("kernel", tarfile.REGTYPE),
                           ("link", tarfile.SYMTYPE), ("link", tarfile.LNKTYPE)):
            member = tarfile.TarInfo(name)
            member.type = kind
            self.pack(extra=member)
            with self.subTest(member=name), self.assertRaisesRegex(ValueError, "unexpected"):
                self.consume()
            self.assertFalse(self.dest.exists())
        del self.files["System.map"]
        self.pack()
        with self.assertRaisesRegex(ValueError, "missing"):
            self.consume()

    def test_reject_invalid_kernel_or_config_even_with_matching_hash(self):
        for name in ("kernel", "kernel.config"):
            data = self.files[name]
            self.files[name] = b"invalid"
            self.pack()
            with self.subTest(member=name), self.assertRaises(subprocess.CalledProcessError):
                self.consume()
            self.assertFalse(self.dest.exists())
            self.files[name] = data


if __name__ == "__main__":
    unittest.main()
