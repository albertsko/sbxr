import io
import tarfile
import unittest

import docker


def layer(*entries):
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for path, data in entries:
            member = tarfile.TarInfo(path)
            member.mode = 0o755
            member.size = len(data)
            archive.addfile(member, io.BytesIO(data))
    return buffer.getvalue()


class ImageFilesTest(unittest.TestCase):
    def test_flattened_and_layered_images_have_the_same_files(self):
        flat = {}
        binary = ("./usr/bin/docker", b"new")
        status = (docker.STATUS, b"packages")
        docker.apply_layer(flat, layer(status, binary), "flat")
        files = {}
        docker.apply_layer(files, layer(status, ("usr/bin/docker", b"old"), ("usr/bin/ctr", b"gone")), "base")
        docker.apply_layer(files, layer(binary, ("usr/bin/.wh..wh..opq", b"")), "update")
        self.assertEqual(files["usr/bin/docker"], (b"new", "update"))
        self.assertEqual(files[docker.STATUS], (b"packages", "base"))
        self.assertEqual({k: v[0] for k, v in flat.items()}, {k: v[0] for k, v in files.items()})

    def test_deleted_binary_is_not_attributed_to_lower_layer(self):
        files = {}
        docker.apply_layer(files, layer(("usr/bin/ctr", b"gone")), "base")
        docker.apply_layer(files, layer(("usr/bin/.wh.ctr", b"")), "update")
        self.assertNotIn("usr/bin/ctr", files)

    def test_reject_ambiguous_binary(self):
        with self.assertRaises(ValueError):
            docker.apply_layer({}, layer(("usr/bin/docker", b"first"), ("./usr/bin/docker", b"second")), "base")

    def test_wrong_elf_architecture(self):
        data = b"\x7fELF\x02\x01" + bytes(12) + b"\x3e\x00"
        with self.assertRaises(ValueError):
            docker.inspect(data, "arm64", "usr/bin/docker", "1", None)


if __name__ == "__main__":
    unittest.main()
