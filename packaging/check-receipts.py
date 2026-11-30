"""Check the environment-reviewer's evidence references against this candidate."""

import json
import os
from pathlib import Path
import re
import sys


record = json.loads(Path(sys.argv[1]).read_text())
version = record["version"]
receipts = json.loads(os.environ["RECEIPTS"])
if set(receipts.get("linux_arm64", {})) != {"static"}:
    raise SystemExit("linux_arm64 requires only the static receipt; runtime is deferred")
for target, gates in {
    "darwin_arm64": ("physical-boot", "brew-upgrade", "helper-identity", "quickstart", "macos-suite", "measurement"),
    "linux_amd64": ("kvm-boot", "quickstart", "linux-suite", "reproducibility"),
    "linux_arm64": ("static",),
}.items():
    sha = record["archives"][f"sbxr_{version}_{target}.tar.gz"]
    for gate in gates:
        receipt = receipts.get(target, {}).get(gate, {})
        if not (receipt.get("archive_sha256") == sha and receipt.get("result") == "pass"
                and re.fullmatch(r"https://[^\s]+", receipt.get("evidence", ""))
                and re.fullmatch(r"[0-9a-f]{64}", receipt.get("evidence_sha256", ""))):
            raise SystemExit(f"invalid evidence: {target}/{gate}")
