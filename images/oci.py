"""Wrap the native guest filesystem in a single-layer OCI image layout."""

import hashlib
import io
import json
import platform
import sys
import tarfile
from pathlib import Path


def write(archive, name, data):
    header = tarfile.TarInfo(name)
    header.size = len(data)
    archive.addfile(header, io.BytesIO(data))


def blob(archive, kind, stream):
    digest = hashlib.file_digest(stream, "sha256").hexdigest()
    stream.seek(0, io.SEEK_END)
    header = tarfile.TarInfo("blobs/sha256/" + digest)
    header.size = stream.tell()
    stream.seek(0)
    archive.addfile(header, stream)
    return {
        "mediaType": f"application/vnd.oci.image.{kind}",
        "digest": "sha256:" + digest,
        "size": header.size,
    }


def build(layer_path, output):
    arch = {"arm64": "arm64", "aarch64": "arm64", "x86_64": "amd64"}[platform.machine()]
    target = {"os": "linux", "architecture": arch}
    with tarfile.open(output, "x") as archive, layer_path.open("rb") as stream:
        layer = blob(archive, "layer.v1.tar", stream)
        config = {
            **target,
            "rootfs": {"type": "layers", "diff_ids": [layer["digest"]]},
            "config": {
                "Entrypoint": ["/sbin/init"],
                "StopSignal": "SIGRTMIN+3",
                "Env": ["PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"],
                "WorkingDir": "/",
            },
        }
        manifest = {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.manifest.v1+json",
            "config": blob(archive, "config.v1+json", io.BytesIO(json.dumps(config).encode())),
            "layers": [layer],
        }
        image = blob(archive, "manifest.v1+json", io.BytesIO(json.dumps(manifest).encode()))
        index = {"schemaVersion": 2, "manifests": [{**image, "platform": target}]}
        write(archive, "index.json", json.dumps(index).encode())
        write(archive, "oci-layout", b'{"imageLayoutVersion":"1.0.0"}')
    print(image["digest"])


if __name__ == "__main__":
    build(Path(sys.argv[1]), Path(sys.argv[2]))
