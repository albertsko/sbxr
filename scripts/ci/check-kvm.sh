#!/usr/bin/env bash
set -euo pipefail

if [[ ! -c /dev/kvm ]]; then
	echo 'This runner does not expose /dev/kvm.' >&2
	exit 1
fi

# Give only the disposable runner user access. Never run the build as root.
if [[ ! -r /dev/kvm || ! -w /dev/kvm ]]; then
	sudo chown "$(id -u)" /dev/kvm
fi
python3 scripts/ci/check-kvm.py
