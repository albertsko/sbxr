import io
import tarfile
import unittest

import docker
import docker_upstream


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

    def test_interpreter_follows_image_links_and_requires_dpkg_ownership(self):
        path = "usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2"
        elf = b"\x7fELF\x02\x01" + bytes(12) + b"\x3e\x00"
        files = {
            "lib64": ("usr/lib64", "base"),
            "usr/lib64/ld-linux-x86-64.so.2": ("../lib/x86_64-linux-gnu/ld-linux-x86-64.so.2", "base"),
            path: (elf, "update"),
            **{f"var/lib/dpkg/info/{pkg}:amd64.list": (b"", "base") for pkg in docker.NATIVE},
        }
        name = "/lib64/ld-linux-x86-64.so.2"
        with self.assertRaises(ValueError):
            docker.library(files, "amd64", name)
        files["var/lib/dpkg/info/libc6:amd64.list"] = (("/" + path + "\n").encode(), "update")
        actual = docker.library(files, "amd64", name)
        self.assertEqual(actual["package"], "libc6")
        self.assertEqual(actual["sha256"], docker.sha(elf))
        self.assertEqual(actual["layer"], "update")

    def test_preserve_header_without_adding_program_text(self):
        headers = {}
        text = b"/* Copyright A */\n// SPDX-License-Identifier: MIT"
        docker_upstream.header_notice(headers, "foo.go", text + b"\npackage foo")
        docker_upstream.header_notice(headers, "bar.go", text + b"\npackage bar")
        self.assertEqual(headers, {text: ["foo.go", "bar.go"]})


if __name__ == "__main__":
    unittest.main()
