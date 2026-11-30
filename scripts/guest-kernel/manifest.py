"""Write the revision 1 binary manifest for the staged archive members."""

import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys


def version(program):
    return subprocess.check_output([program, "--version"], text=True).splitlines()[0]


def digest(member):
    with Path(member).open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


arch, release = sys.argv[1:]
members = ("kernel", "kernel.config", "System.map", "modules.builtin",
           "modules.builtin.modinfo", "COPYING", "NOTICE")
env = os.environ
manifest = {
    "schema": 1,
    "arch": arch,
    "format": {"arm64": "raw", "amd64": "elf"}[arch],
    "release": release,
    "version": env["KERNEL_VERSION"],
    "revision": env["KERNEL_REVISION"],
    "source_sha256": env["KERNEL_SOURCE_SHA256"],
    "seed_commit": env["KERNEL_SEED_COMMIT"],
    "seed_sha256": env["KERNEL_SEED_SHA256_" + arch.upper()],
    "builder": env["KERNEL_BUILDER"],
    "epoch": int(env["KERNEL_EPOCH"]),
    "clang": version("clang"),
    "lld": version("ld.lld"),
    "files": {name: digest(name) for name in members},
}
print(json.dumps(manifest, indent=2, sort_keys=True))
