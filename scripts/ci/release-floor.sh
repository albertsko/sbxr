#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
sbxr-build release-check-candidate candidate
archive=$(jq -er --arg arch "$ARCH" '.archives | keys[] | select(endswith("_linux_"+$arch+".tar.gz"))' candidate/record.json)
sha=$(jq -er --arg name "$archive" '.archives[$name]' candidate/record.json)
mise run release:inspect-linux "candidate/$archive" "$sha"
