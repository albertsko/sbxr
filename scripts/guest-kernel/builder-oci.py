"""Validate a single-platform OCI archive and optionally normalize its outer tar."""

import hashlib
import io
import json
import re
import sys
import tarfile


def require(ok, message):
    if not ok:
        raise ValueError(message)


def inspect(archive, arch, output):
    files = {}
    for member in archive:
        if member.isdir():
            continue
        name = member.name.removeprefix("./")
        require(member.isfile() and name not in files, f"unexpected member: {name}")
        require(
            name in {"index.json", "oci-layout", "manifest.json"}
            or re.fullmatch(r"blobs/sha256/[0-9a-f]{64}", name),
            f"unexpected file: {name}",
        )
        files[name] = member

    def read_json(name):
        require(files[name].size < 4 * 1024 * 1024, f"oversized metadata: {name}")
        with archive.extractfile(files[name]) as source:
            return json.load(source)

    def blob(desc, media):
        digest = desc["digest"]
        require(re.fullmatch(r"sha256:[0-9a-f]{64}", digest), f"invalid digest: {digest}")
        name = digest.replace("sha256:", "blobs/sha256/")
        require(desc["mediaType"] == media and desc["size"] == files[name].size, name)
        with archive.extractfile(files[name]) as source:
            h = hashlib.sha256()
            while chunk := source.read(1024 * 1024):
                h.update(chunk)
        require(h.hexdigest() == digest[7:], f"digest mismatch: {name}")
        return name

    require(read_json("oci-layout")["imageLayoutVersion"] == "1.0.0", "wrong OCI layout")
    (descriptor,) = read_json("index.json")["manifests"]
    manifest_path = blob(descriptor, "application/vnd.oci.image.manifest.v1+json")
    manifest = read_json(manifest_path)
    config_path = blob(manifest["config"], "application/vnd.oci.image.config.v1+json")
    config = read_json(config_path)
    require((config["os"], config["architecture"]) == ("linux", arch), "wrong platform")
    (layer,) = manifest["layers"]
    layer_path = blob(layer, "application/vnd.oci.image.layer.v1.tar+gzip")
    blobs = {manifest_path, config_path, layer_path}
    tag = f"native-{arch}"
    entry = {k: descriptor[k] for k in ("digest", "mediaType", "size")}
    entry["platform"] = {"os": "linux", "architecture": arch}
    entry["annotations"] = {
        "io.containerd.image.name": f"docker.io/library/sbxr-kernel-builder:{tag}",
        "org.opencontainers.image.ref.name": tag,
    }
    meta = {
        "index.json": {"schemaVersion": 2, "manifests": [entry]},
        "oci-layout": {"imageLayoutVersion": "1.0.0"},
    }

    if output is not None:
        with tarfile.open(output, "x:", format=tarfile.USTAR_FORMAT) as target:
            for name in sorted(blobs | meta.keys()):
                info = tarfile.TarInfo(name)
                if name in meta:
                    data = json.dumps(meta[name], separators=(",", ":"), sort_keys=True).encode()
                    info.size = len(data)
                    target.addfile(info, io.BytesIO(data))
                    continue
                info.size = files[name].size
                with archive.extractfile(files[name]) as source:
                    target.addfile(info, source)
    else:
        require(set(files) == blobs | meta.keys(), "archive contains unrelated files")
        for name, expected in meta.items():
            require(read_json(name) == expected, f"unexpected {name}")
    return descriptor["digest"]


if __name__ == "__main__":
    arch, path, *destination = sys.argv[1:]
    with tarfile.open(path, "r:") as archive:
        print(inspect(archive, arch, destination[0] if destination else None))
