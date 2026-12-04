#!/usr/bin/env python3
"""Assert required kernel capabilities against the resolved olddefconfig output."""

import argparse
from pathlib import Path
import re


CONFIG_DIR = Path(__file__).with_name("config")
FORK_ONLY = {"CONFIG_TSI", "CONFIG_ARM64_ACTLR_STATE",
             "CONFIG_ARM64_MEMORY_MODEL_CONTROL", "CONFIG_CAN_VIRTIO_CAN"}


def read_config(path):
    values = {}
    for number, line in enumerate(path.read_text().splitlines(), 1):
        if match := re.fullmatch(r"(CONFIG_[A-Za-z0-9_]+)=(.+)", line):
            name, value = match.groups()
        elif match := re.fullmatch(r"# (CONFIG_[A-Za-z0-9_]+) is not set", line):
            name, value = match[1], "n"
        elif not line or line.startswith("#") and not line.startswith("# CONFIG_"):
            continue
        else:
            raise ValueError(f"{path}:{number}: invalid config line: {line}")
        if name in values:
            raise ValueError(f"{path}:{number}: duplicate {name}")
        values[name] = value
    return values


def check(arch, path):
    required = read_config(CONFIG_DIR / "common.config")
    required.update(read_config(CONFIG_DIR / f"{arch}.config"))
    actual = read_config(path)
    errors = []
    for name, expected in required.items():
        # Kconfig can omit disabled options, e.g. BASE_SMALL without EXPERT.
        if actual.get(name, "n") != expected:
            errors.append(f"{name}: expected {expected}, got {actual.get(name, '<absent>')}")
    for name, value in actual.items():
        if value == "m":
            errors.append(f"{name}: module not allowed")
        if name in FORK_ONLY:
            errors.append(f"{name}: fork-only symbol not allowed")
    return errors


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("arch", choices=("arm64", "amd64"))
    parser.add_argument("finalconfig", type=Path)
    args = parser.parse_args()
    try:
        errors = check(args.arch, args.finalconfig)
    except (OSError, ValueError) as exc:
        parser.exit(1, f"{exc}\n")
    if errors:
        parser.exit(1, "\n".join(errors) + "\n")


if __name__ == "__main__":
    main()
