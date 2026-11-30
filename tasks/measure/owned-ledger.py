"""Capture only the private install's processes and their descendants, never global process argv."""

import json
import os
from pathlib import Path
import subprocess
import sys
import time


binary, directory, label = sys.argv[1:]
prefix = str(Path(binary).parent.parent)
rows = {}
for line in subprocess.check_output(["ps", "-axww", "-o", "uid=,pid=,ppid=,command="], text=True).splitlines():
    parts = line.split(None, 3)
    if len(parts) != 4 or int(parts[0]) != os.getuid():
        continue
    pid, parent = map(int, parts[1:3])
    rows[pid] = (parent, parts[3])
owned = {pid for pid, (_, cmd) in rows.items() if cmd.startswith(binary + " ") or
         cmd.startswith(prefix + "/libexec/sbxr/")}
while True:
    more = {pid for pid, (parent, _) in rows.items() if parent in owned} - owned
    if not more:
        break
    owned.update(more)

snapshot = []
for pid in sorted(owned):
    parent, cmd = rows[pid]
    name = cmd[len(binary) + 1:].split()[0] if cmd.startswith(binary + " ") else Path(cmd.split()[0]).name
    row = {"pid": pid, "parent": parent, "role": name, "time_ns": time.time_ns()}
    snapshot.append(row)
    for tool, flags in (("footprint", ["--format", "bytes", "--swapped", "--wired", "--pid"]),
                        ("vmmap", ["-summary"])):
        result = subprocess.run(["/usr/bin/" + tool, *flags, str(pid)], capture_output=True, timeout=20)
        row[tool + "_exit"] = result.returncode
        (Path(directory) / f"{label}-{pid}-{tool}.txt").write_bytes(result.stdout + result.stderr)
(Path(directory) / f"{label}-owned.json").write_text(json.dumps(snapshot, indent=2))
roles = {r["role"] for r in snapshot}
if "__daemon" not in roles or (("__vm" in roles) != (label in {"ready", "strict-idle", "later-idle"})):
    raise ValueError(f"incomplete or unexpected process inventory at {label}: {roles}")
if any(r["footprint_exit"] or r["vmmap_exit"] for r in snapshot):
    raise ValueError(f"region inspection failed at {label}")
