"""Compare two unmounted ext4 inventories. Emit the exact removed cache paths."""

import os
import subprocess
import sys
from importlib.util import source_from_cache
from pathlib import PurePosixPath


def inventory(image):
    entries = {}
    directories = ["/"]
    while directories:
        commands = "".join(f'ls -p "{directory}"\n' for directory in directories)
        listing = subprocess.run(
            [os.environ.get("DEBUGFS", "debugfs"), "-f", "-", image],
            input=commands, capture_output=True, text=True, check=True,
        )
        if len(listing.stderr.splitlines()) != 1 or not listing.stderr.startswith("debugfs "):
            raise SystemExit(listing.stderr)
        directories = []
        for line in listing.stdout.splitlines():
            if line.startswith('debugfs: ls -p "'):
                directory = PurePosixPath(line.removeprefix('debugfs: ls -p "').removesuffix('"'))
            elif line:
                _, _, mode, uid, gid, name, size, _ = line.split("/")
                if name in (".", ".."):
                    continue
                path = directory / name
                entries[path] = mode, uid, gid, size
                if mode.startswith("04"):
                    directories.append(path)
    return entries


before, after = (inventory(image) for image in sys.argv[1:])
if added := after.keys() - before.keys():
    raise SystemExit(f"Unexpected additions: {sorted(added)}")
for path, metadata in after.items():
    if before[path] != metadata:
        raise SystemExit(f"Unexpected metadata change: {path}")
removed = sorted(before.keys() - after.keys())
if not removed:
    raise SystemExit("No bytecode removed")
for path in removed:
    if not path.is_relative_to("/usr/lib") or not path.parts[3].startswith("python"):
        raise SystemExit(f"Unexpected removal outside /usr/lib: {path}")
    if path.parent.name != "__pycache__" or path.suffix != ".pyc":
        raise SystemExit(f"Not cached bytecode: {path}")
    source = PurePosixPath(source_from_cache(str(path)))
    if not after[source][0].startswith("10"):
        raise SystemExit(f"Not a retained regular source: {source}")
    print(path)
print(f"{len(removed)} caches, {sum(int(before[p][3]) for p in removed)} bytes", file=sys.stderr)
