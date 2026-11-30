"""Extract a path-free ledger from a completed macOS full-ledger run. Values in bytes."""

from pathlib import Path
import json
import re
import sys

d = Path(sys.argv[1])
log = (d / "test.log").read_text()
phases = {}
for match in re.finditer(r"ledger ([\w-]+) (.+?) gate_used=(\d+)\n", log):
    label, timestamp, used = match.groups()
    block = log[match.end():].split("Swapouts:", 1)[0]
    pagesize = int(re.search(r"page size of (\d+) bytes", block)[1])
    counters = {k: int(re.search(re.escape(k) + r":\s*(\d+)\.", block)[1]) * pagesize
                for k in ("Pages wired down", "Anonymous pages", "Pages purgeable",
                          "Pages occupied by compressor", "File-backed pages")}
    rows = json.loads((d / f"{label}-owned.json").read_text())
    for row in rows:
        f = (d / f"{label}-{row['pid']}-footprint.txt").read_text()
        row["phys_footprint"] = int(re.search(r"phys_footprint:\s+(\d+) B", f)[1])
        regions = {}
        for line in f.splitlines():
            m = re.fullmatch(r"\s*(\d+) B\s+(\d+) B\s+(\d+) B\s+(\d+) B\s+(\d+) B\s+\d+\s+(.+?)\s*", line)
            if m:
                regions[m[6]] = dict(zip(("dirty", "swapped", "clean", "reclaimable", "wired"), map(int, m.groups()[:5])))
        row["regions"] = regions
        vm = (d / f"{label}-{row['pid']}-vmmap.txt").read_text()
        section = vm.split("REGION TYPE", 1)[1].split("\nMALLOC ZONE", 1)[0]
        row["vmmap_regions"] = [line.strip() for line in section.splitlines()
                                if re.search(r"\d[KMGT]?\s+\d+[KMGT]?\s+", line) and "0x" not in line]
    phases[label] = {"at": timestamp, "gate_used": int(used), "counters": counters, "processes": rows}
if len(phases) != 8:
    raise ValueError(f"expected eight checkpoints, found {list(phases)}")
print(json.dumps({"receipt": json.loads((d / "receipt.json").read_text()), "phases": phases}, indent=2))
