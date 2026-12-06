#!/usr/bin/env bash
set -euo pipefail

UBUNTU_SOURCES=${UBUNTU_SOURCES:-/etc/apt/sources.list.d/ubuntu.sources}
simulation=$(apt-get "$@" -o Dir::Etc::sourcelist="$UBUNTU_SOURCES" -o Dir::Etc::sourceparts=- -s upgrade)
upgrades=$(grep '^Inst ' <<<"$simulation" || true)
[[ -n "$upgrades" ]] || exit 0
printf '%s\n' "$upgrades" >&2
exit 1
