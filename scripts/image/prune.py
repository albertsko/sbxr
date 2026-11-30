"""Prune only completed image builds in sbxr's own cache."""

import os
import re
import shutil
import sys
import time
from pathlib import Path


def prune(cache_home, current):
    root = cache_home / "sbxr/deps/image"
    if root.resolve() != cache_home.resolve() / "sbxr/deps/image" or current.parent != root:
        return
    entries = []
    for entry in root.iterdir():
        if entry == current or not re.fullmatch("[0-9a-f]{32}", entry.name):
            continue
        if entry.is_symlink() or not entry.is_dir():
            continue
        builds = list(entry.iterdir())
        if builds and all(
            b.name in {"linux-amd64", "linux-arm64"} and not b.is_symlink() and (b / "SHA256SUMS").is_file()
            for b in builds
        ):
            entries.append((entry.stat().st_mtime, entry))
    # A running VM test can still read a recently used image.
    for modified, entry in sorted(entries, reverse=True)[4:]:
        if modified < time.time() - 7200:
            shutil.rmtree(entry)


if __name__ == "__main__":
    prune(Path(os.environ.get("XDG_CACHE_HOME") or Path.home() / ".cache"), Path(sys.argv[1]))
