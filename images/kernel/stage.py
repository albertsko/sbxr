"""Verify the pinned kernel archive before exposing any files to BuildKit."""

import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile

if sys.version_info < (3, 11):
    raise SystemExit("images/kernel/stage.py needs Python 3.11 or newer (hashlib.file_digest)")


MEMBERS = {"kernel", "System.map", "kernel.config", "modules.builtin",
           "modules.builtin.modinfo", "COPYING", "NOTICE"}
ROOT = Path(__file__).resolve().parents[2]
BUILDER_REF = ROOT / "scripts/guest-kernel/builder.ref"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def unpack(archive, stage):
    remaining = MEMBERS | {"manifest.json"}
    with tarfile.open(archive, "r|gz") as tar:
        for member in tar:
            require(member.type in {tarfile.REGTYPE, tarfile.AREGTYPE}
                    and member.name in remaining, f"unexpected archive member: {member.name}")
            remaining.remove(member.name)
            require(member.size > 0, f"empty kernel member: {member.name}")
            with (stage / member.name).open("xb") as out:
                shutil.copyfileobj(tar.extractfile(member), out)
    require(not remaining, f"missing kernel members: {sorted(remaining)}")


def verify_builder(manifest, arch, ref):
    rows = [fields for line in ref.read_text().splitlines()
            if (fields := line.split()) and fields[0] == arch]
    require(len(rows) == 1 and len(rows[0]) == 2 and re.fullmatch(r"sha256:[0-9a-f]{64}", rows[0][1]),
            f"missing, invalid or duplicate {arch} builder in {ref}")
    require(manifest.get("builder") == f"sbxr-kernel-builder@{rows[0][1]}", f"invalid kernel manifest builder for {arch}")


def verify(stage, arch, env):
    manifest = json.loads((stage / "manifest.json").read_text())
    verify_builder(manifest, arch, BUILDER_REF)
    release = f"{env['KERNEL_VERSION']}-{env['KERNEL_REVISION']}"
    require(re.fullmatch(r"[0-9][a-zA-Z0-9.+-]*", release)
            and env["KERNEL_RELEASE_TAG"] == f"guest-kernel-v{release}", "kernel release identity")
    expected = {
        "schema": 1, "arch": arch, "format": {"arm64": "raw", "amd64": "elf"}[arch],
        "release": release, "version": env["KERNEL_VERSION"], "revision": env["KERNEL_REVISION"],
        "source_sha256": env["KERNEL_SOURCE_SHA256"],
        "seed_commit": env["KERNEL_SEED_COMMIT"], "seed_sha256": env[f"KERNEL_SEED_SHA256_{arch.upper()}"],
        "epoch": int(env["KERNEL_EPOCH"]), "files": {name: digest(stage / name) for name in MEMBERS},
    }
    for key, value in expected.items():
        require(manifest.get(key) == value, f"invalid kernel manifest {key}")
    for script, member in (("assert-config.py", "kernel.config"), ("validate-kernel.py", "kernel")):
        subprocess.run([sys.executable, "-I", ROOT / "scripts/guest-kernel" / script, arch, stage / member], check=True)
    return release


def stage_kernel(archive, dest, arch, env):
    require(digest(archive) == env[f"KERNEL_ARCHIVE_SHA256_{arch.upper()}"], "kernel archive digest mismatch")
    with tempfile.TemporaryDirectory(dir=dest.parent) as temp:
        stage = Path(temp) / "validated"
        stage.mkdir()
        unpack(archive, stage)
        release = verify(stage, arch, env)
        source = f"https://github.com/albertsko/sbxr/releases/download/{env['KERNEL_RELEASE_TAG']}/sbxr-kernel-v{release}-source.tar.gz"
        source_hash = env["KERNEL_SOURCE_ARCHIVE_SHA256"]
        require(re.fullmatch("[0-9a-f]{64}", source_hash), "invalid corresponding source digest")
        template = (ROOT / "packaging/kernel-NOTICE.txt").read_text()
        (stage / "kernel-NOTICE.txt").write_text(template.format(source=source, sha256=source_hash, release=release)
                                                 + "\n" + (stage / "NOTICE").read_text())
        stage.rename(dest)
    return release


if __name__ == "__main__":
    archive, dest, arch = sys.argv[1:]
    try:
        print(stage_kernel(Path(archive), Path(dest), arch, os.environ))
    except (OSError, ValueError, tarfile.TarError) as err:
        sys.exit(f"kernel stage: {err}")
