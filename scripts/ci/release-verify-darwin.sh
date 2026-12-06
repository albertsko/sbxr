#!/usr/bin/env bash
set -euo pipefail
archive=$(basename candidate/*_darwin_arm64.tar.gz)
sha=$(jq -er --arg name "$archive" '.archives[$name]' candidate/record.json)
sbxr-build release-check-candidate candidate
jq -e --arg run "$GITHUB_RUN_ID" --arg commit "$GITHUB_SHA" --arg tag "$GITHUB_REF_NAME" \
	'.run == $run and .commit == $commit and .tag == $tag' candidate/record.json >/dev/null
mise run release:inspect-darwin "candidate/$archive" "$sha"
version=$(jq -er .version candidate/record.json)
mise run release:check-upgrade "$version" "candidate/$archive" "$sha"
