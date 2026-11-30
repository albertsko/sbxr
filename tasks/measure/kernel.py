"""Capture kernel size evidence or compare two completed test:measure runs."""

import hashlib
import json
import os
import platform
import struct
import sys
from pathlib import Path


def digest(path):
    with path.open("rb") as stream:
        checksum = hashlib.sha256()
        for chunk in iter(lambda: stream.read(1 << 20), b""):
            checksum.update(chunk)
        return checksum.hexdigest()


def load_totals(path):
    with path.open("rb") as stream:
        header = stream.read(64)
        if header[:6] != b"\x7fELF\x02\x01":
            raise ValueError("expected a little-endian ELF64 kernel")
        offset = struct.unpack_from("<Q", header, 32)[0]
        size, count = struct.unpack_from("<HH", header, 54)
        file_bytes = mem_bytes = 0
        for i in range(count):
            stream.seek(offset + size * i)
            kind, _, _, _, _, filesz, memsz, _ = struct.unpack("<IIQQQQQQ", stream.read(56))
            if kind == 1:
                file_bytes += filesz
                mem_bytes += memsz
        if not 0 < file_bytes <= mem_bytes:
            raise ValueError("invalid PT_LOAD totals")
        return {"file_bytes": file_bytes, "memory_bytes": mem_bytes}


def capture(image):
    manifest = json.loads((image / "manifest.json").read_text())
    kernel = image / "kernel"
    archive = os.environ.get("SBXR_MEASURE_KERNEL_ARCHIVE")
    return {
        "host": platform.node(),
        "kernel_release": manifest["kernel_release"],
        "kernel_sha256": digest(kernel),
        "sizes": {n: (image / n).stat().st_size for n in ("kernel", "initramfs.cpio", "root.ext4")},
        "pt_load": load_totals(kernel) if manifest["arch"] == "amd64" else None,
        "archive": {"name": Path(archive).name, "bytes": Path(archive).stat().st_size,
                    "sha256": digest(Path(archive))} if archive else None,
    }


def ubuntu_kernel_package(line):
    # These are the kernel payload and its dependencies, not general userspace differences.
    name = line.split("\t", 1)[0]
    return name.startswith(("linux-image-", "linux-modules-", "linux-main-modules-")) or name in {"linux-base", "wireless-regdb"}


def evidence(run):
    def read(name):
        return json.loads((run / name).read_text())

    receipt = read("receipt.json")
    data = read("stage5-measurements.json")
    kernel = read("kernel.json")
    manifest = read("manifest.json")
    pairs = data["pairs"]
    states = [p["data_state"] for p in pairs]
    if (receipt["recipe"] != "paired" or not data["limit_enforced"] or data["stage"] != "complete"
            or receipt["host_condition"] != "quiet" or data["measurement_error"]
            or not kernel["archive"] or states != ["newly-created-host", "persistent", "persistent"]):
        raise ValueError(f"{run}: incomplete or non-quiet acceptance evidence")
    hardware = (run / "hardware.txt").read_text().splitlines()
    # Linux lscpu includes live frequency and utilization. Keep the raw file, not those counters as identity.
    if data["platform"].startswith("linux/"):
        hardware = [line for line in hardware if "MHz" not in line and "scaling" not in line]
    controls = [kernel["host"], hardware, data["guest"], data["platform"],
                manifest["ubuntu_image"], manifest["ubuntu_snapshot"], receipt["harness_blob"],
                [line for line in (run / "packages.tsv").read_text().splitlines()
                 if not ubuntu_kernel_package(line)],
                [line for line in (run / "payload.sha256").read_text().splitlines()
                 if "libkrun" in line or "sbxr-keychain-helper" in line]]
    return controls, {**kernel, "run": str(run), "passed": receipt["exit_status"] == 0 and data["passed"] and data["within_limit"],
                      "median_growth_bytes": data["median_growth_bytes"],
                      "growth_range_bytes": data["growth_range_bytes"], "within_target": data["within_target"],
                      "boot_to_info_ns": [(p["data_state"], p["spawn_to_docker_info_ns"]) for p in pairs]}


def main(action, first, second):
    if action == "capture":
        (second / "kernel.json").write_text(json.dumps(capture(first), indent=2) + "\n")
    elif action == "compare":
        old_controls, old = evidence(first)
        new_controls, new = evidence(second)
        if old_controls != new_controls or old["kernel_sha256"] == new["kernel_sha256"]:
            sys.exit("not comparable: controls differ or kernels are identical")
        print(json.dumps({"baseline": old, "candidate": new}, indent=2))
        if not new["passed"]:
            sys.exit("candidate failed acceptance")
    else:
        sys.exit("usage: kernel.py capture IMAGE RUN | compare BASELINE_RUN CANDIDATE_RUN")


if __name__ == "__main__":
    main(sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3]))
