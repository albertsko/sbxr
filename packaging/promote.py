"""Publish only the six approved files. Never repair or overwrite a release."""

import argparse
from hashlib import file_digest
import json
import os
from pathlib import Path
import re
import subprocess
from tempfile import TemporaryDirectory


def sha(path):
    with path.open("rb") as stream:
        return file_digest(stream, "sha256").hexdigest()


def manifest(candidate):
    record = json.loads((candidate / "record.json").read_bytes())
    version = record["version"]
    if not re.fullmatch(r"[0-9][0-9A-Za-z.+-]*", version):
        raise ValueError("invalid version")
    archives = record["archives"]
    targets = ("darwin_arm64", "linux_amd64", "linux_arm64")
    if set(archives) != {f"sbxr_{version}_{target}.tar.gz" for target in targets}:
        raise ValueError("unexpected archive set")
    checksums = (candidate / "checksums.txt").read_text().splitlines()
    if sorted(checksums) != sorted(f"{digest}  {name}" for name, digest in archives.items()):
        raise ValueError("unexpected checksums.txt")
    files = {**archives, "sbxr.rb": record["formula_sha256"]}
    for name, digest in files.items():
        if sha(candidate / name) != digest:
            raise ValueError(f"digest mismatch: {name}")
    formula = (candidate / "sbxr.rb").read_text().splitlines()
    archive = f"sbxr_{version}_darwin_arm64.tar.gz"
    url = f"https://github.com/albertsko/sbxr/releases/download/v{version}/{archive}"
    for field, value in (("url", url), ("sha256", archives[archive]), ("version", version)):
        # Nested Homebrew resources have their own URLs and checksums.
        if [line for line in formula if line.startswith(f"  {field} ")] != [f'  {field} "{value}"']:
            raise ValueError(f"unexpected formula {field}")
    return record["tag"], {**files, **{name: sha(candidate / name) for name in ("checksums.txt", "record.json")}}


def promote(mode, candidate):
    tag, files = manifest(candidate)
    if mode == "dry-run":
        print("Verified publication manifest:", ", ".join(sorted(files)))
        return
    if not tag or tag != os.environ["GITHUB_REF_NAME"]:
        raise ValueError("expected candidate for the selected tag")
    gh = ["gh", "release"]
    view = [*gh, "view", tag, "--json", "assets,isDraft"]
    with TemporaryDirectory() as work:
        if mode == "publish" and subprocess.run(view, stdout=subprocess.DEVNULL).returncode:
            notes = Path(work, "notes")
            notes.write_bytes(subprocess.check_output(["git", "for-each-ref", "--format=%(contents)", f"refs/tags/{tag}"]))
            subprocess.run([*gh, "create", tag, "--verify-tag", "--latest", "--notes-file", notes,
                            *(candidate / name for name in files)], check=True)
        release = json.loads(subprocess.check_output(view))
        if release["isDraft"] or sorted(asset["name"] for asset in release["assets"]) != sorted(files):
            raise ValueError("published assets differ from the approved file list")
        dest = Path(work, "downloads")
        subprocess.run([*gh, "download", tag, "--dir", dest], check=True)
        for name, digest in files.items():
            if sha(dest / name) != digest:
                raise ValueError(f"published digest mismatch: {name}")


parser = argparse.ArgumentParser()
parser.add_argument("mode", choices=("dry-run", "publish", "verify"))
parser.add_argument("candidate", type=Path)
args = parser.parse_args()
promote(args.mode, args.candidate)
