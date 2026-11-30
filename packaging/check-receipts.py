"""Check the environment-reviewer's evidence references against this candidate."""

import json
import os
from pathlib import Path
import re
import sys


record = json.loads(Path(sys.argv[1]).read_text())
version = record["tag"].removeprefix("v")
receipts = json.loads(os.environ["RECEIPTS"])
for target, gates in {
    "darwin_arm64": ("physical-boot", "brew-upgrade", "helper-identity", "quickstart", "macos-suite", "measurement"),
    "linux_amd64": ("kvm-boot", "quickstart", "linux-suite", "reproducibility"),
    "linux_arm64": ("static",),
}.items():
    sha = record["archives"][f"sbxr_{version}_{target}.tar.gz"]
    for gate in gates:
        receipt = receipts[target][gate]
        if not (receipt["archive_sha256"] == sha and receipt["result"] == "pass"
                and re.fullmatch(r"https://[^\s]+", receipt["evidence"])):
            raise SystemExit(f"invalid evidence: {target}/{gate}")
