import hashlib
import io
import json
import runpy
import tarfile
import tempfile
import unittest
from pathlib import Path

inspect = runpy.run_path(str(Path(__file__).with_name("builder-oci.py")))["inspect"]
OCI = "application/vnd.oci.image."


def image():
    files = {"oci-layout": b'{"imageLayoutVersion":"1.0.0"}'}

    def blob(data, media):
        digest = hashlib.sha256(data).hexdigest()
        files["blobs/sha256/" + digest] = data
        return {"digest": "sha256:" + digest, "size": len(data), "mediaType": OCI + media}

    config = blob(b'{"os":"linux","architecture":"arm64"}', "config.v1+json")
    layer = blob(b"test layer", "layer.v1.tar+gzip")
    manifest = blob(json.dumps({"layers": [layer], "config": config}).encode(), "manifest.v1+json")
    files["index.json"] = json.dumps({"manifests": [manifest]}).encode()
    return files, manifest["digest"]


def archive(files, reverse=False):
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w") as tar:
        for index, name in enumerate(sorted(files, reverse=reverse)):
            info = tarfile.TarInfo(name)
            info.mtime = index + int(reverse)
            info.size = len(files[name])
            tar.addfile(info, io.BytesIO(files[name]))
    buffer.seek(0)
    return tarfile.open(fileobj=buffer)


class OCILayout(unittest.TestCase):
    def test_normalize_and_revalidate(self):
        files, digest = image()
        with tempfile.TemporaryDirectory() as tmp:
            paths = [Path(tmp, x) for x in ("a", "b")]
            for order, path in enumerate(paths):
                with archive(files, reverse=bool(order)) as tar:
                    self.assertEqual(digest, inspect(tar, "arm64", path))
            self.assertEqual(paths[0].read_bytes(), paths[1].read_bytes())
            with tarfile.open(paths[0]) as tar:
                self.assertEqual(digest, inspect(tar, "arm64", None))

    def test_corruption_platform_and_path(self):
        files, _ = image()
        with archive(files) as tar, self.assertRaisesRegex(ValueError, "wrong platform"):
            inspect(tar, "amd64", None)
        with archive(files | {"../escape": b""}) as tar, self.assertRaisesRegex(ValueError, "unexpected file"):
            inspect(tar, "arm64", None)
        layer = next(k for k, v in files.items() if v == b"test layer")
        with archive(files | {layer: b"fake layer"}) as tar, self.assertRaisesRegex(ValueError, "digest mismatch"):
            inspect(tar, "arm64", None)
