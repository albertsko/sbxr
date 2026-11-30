"""Summarize a completed trace diagnostic without exporting guest or worker logs."""

import json
from pathlib import Path
import re
import sys


def summarize(directory):
    receipt = json.loads((directory / "receipt.json").read_text())
    log = (directory / "test.log").read_text()
    used = dict(re.findall(r"diagnostic ([\w+-]+) [^\n]+physical_used_bytes=(\d+)", log))
    footprint = dict(re.findall(r"diagnostic ([\w+-]+) worker_footprint_bytes=(\d+)", log))
    samples = {}
    for label, value in used.items():
        sample = {"host_used_bytes": int(value), "host_growth_bytes": int(value) - int(used["off"])}
        samples[label] = sample
        if label in footprint:
            sample["worker_footprint_bytes"] = int(footprint[label])
        if label == "off":
            continue
        trace = (directory / f"reclaim-{label}.log").read_text()
        mode, = re.findall(r"^S6_RECLAIM startup_mode=(\w+)$", trace, re.M)
        sample["mode"] = mode
        totals = {}
        for key in ("reported_bytes", "aligned_blocks", "replaced_blocks", "fallback_bytes"):
            totals[key] = sum(map(int, re.findall(rf"\b{key}=(\d+)", trace)))
        for outcome in ("true", "false"):
            totals["madvise_" + outcome + "_bytes"] = sum(map(int, re.findall(
                rf"fallback_bytes=(\d+) madvise_ok={outcome}", trace)))
            totals["completed_" + outcome + "_bytes"] = sum(map(int, re.findall(
                rf"completed_range_bytes=(\d+) replacement_ok={outcome}", trace)))
        sample["cumulative"] = totals
    if "freed+60s" not in samples or receipt["exit_status"] != 0:
        raise ValueError(f"incomplete run: {directory}")
    return {
        "receipt": receipt, "samples": samples,
        "guest_cache_kib_in_probe_order": list(map(int, re.findall(r"(?<!Swap)Cached:\s+(\d+) kB", log))),
    }


print(json.dumps([summarize(Path(arg)) for arg in sys.argv[1:]], indent=2))
