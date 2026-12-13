import json
import tempfile
import unittest
from pathlib import Path

import ubuntu


class ImageSourcesTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.inputs = Path(tmp.name)
        self.output = self.inputs / "output"
        manifests = []
        for arch, digit in (("amd64", "a"), ("arm64", "b")):
            digest = "sha256:" + digit * 64
            manifests.append(dict(platform=dict(architecture=arch, os="linux"), digest=digest))
            root = self.inputs / f"image-{arch}"
            root.mkdir()
            (root / "sbxr-docker.digest").write_text(digest + "\n")
            rows = [f"{name}\t{arch}\t1\t{name}\t1" for name in sorted(ubuntu.DOCKER)]
            rows.append(f"libfoo\t{arch}\t2\tfoo\t2")
            rows.append(f"foo-doc\tall\t2\tfoo\t2")
            (root / "sbxr-docker.sources.tsv").write_text(
                "".join(f"{row}\tmissing\t-\t{digest}\n" for row in rows)
            )
        index = self.inputs / "docker-index/index.json"
        index.parent.mkdir()
        index.write_text(json.dumps(dict(manifests=manifests)))

    def test_exact_union_includes_arch_specific_versions(self):
        tsv = self.inputs / "image-amd64/sbxr-docker.sources.tsv"
        tsv.write_text(tsv.read_text().replace("\tfoo\t2", "\tfoo\t1:2"))
        archive = ubuntu.Archive(self.output, False)
        pairs = ubuntu.images(self.inputs, archive, {"images": {}})
        self.assertEqual(pairs, {("foo", "2"), ("foo", "1:2")})

    def test_reject_ubuntu_binary_claiming_docker_source(self):
        tsv = self.inputs / "image-arm64/sbxr-docker.sources.tsv"
        tsv.write_text(tsv.read_text().replace("\tfoo\t2", "\tdocker-ce\t2"))
        with self.assertRaisesRegex(ValueError, "unexpected Docker source"):
            ubuntu.images(self.inputs, ubuntu.Archive(self.output, False), {"images": {}})

    def test_receipt_must_match_external_evidence(self):
        archive = ubuntu.Archive(self.output, False)
        ubuntu.images(self.inputs, archive, {"images": {}})
        archive.finish()
        receipt = self.output / "SHA256SUMS"
        receipt.write_text("")
        verify = ubuntu.Archive(self.output, True)
        ubuntu.images(self.inputs, verify, {"images": {}})
        with self.assertRaisesRegex(ValueError, "SHA256SUMS"):
            verify.finish()
        self.assertEqual(receipt.read_text(), "")

    def test_offline_never_repairs_missing_or_substituted_key(self):
        self.output.mkdir()
        key = self.output / "ubuntu.gpg"
        with self.assertRaises(FileNotFoundError):
            ubuntu.sources(ubuntu.Archive(self.output, True), set(), {})
        key.write_bytes(b"substitute")
        with self.assertRaisesRegex(ValueError, "checksum mismatch"):
            ubuntu.sources(ubuntu.Archive(self.output, True), set(), {})
        self.assertEqual(key.read_bytes(), b"substitute")


if __name__ == "__main__":
    unittest.main()
