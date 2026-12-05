#!/usr/bin/env bash
set -euo pipefail
archive=$(basename candidate/*_darwin_arm64.tar.gz)
sha=$(jq -er --arg name "$archive" '.archives[$name]' candidate/record.json)
sbxr-build release-check-candidate candidate
mise run release:inspect-darwin "candidate/$archive" "$sha"
version=$(jq -er .version candidate/record.json)
mise run release:check-upgrade "$version" "candidate/$archive" "$sha"
