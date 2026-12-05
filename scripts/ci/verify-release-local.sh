#!/usr/bin/env bash
set -euo pipefail
[[ $(uname -sm) == 'Darwin arm64' ]] || {
	echo 'Requires Darwin arm64.' >&2
	exit 1
}
[[ $# == 1 && $1 =~ ^[0-9]+$ ]] || {
	echo 'usage: verify-release-local.sh <run-id>' >&2
	exit 2
}
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
gh run download "$1" --name candidate --dir "$tmp/candidate"
go build -o "$tmp/sbxr-build" ./cmd/sbxr-build
"$tmp/sbxr-build" release-check-candidate "$tmp/candidate"
archive=$(basename "$tmp/candidate/"*_darwin_arm64.tar.gz)
sha=$(jq -er --arg name "$archive" '.archives[$name]' "$tmp/candidate/record.json")
mise run test:quickstart "$tmp/candidate/$archive" "$sha"
version=$(jq -er .version "$tmp/candidate/record.json")
printf 'local release verification passed for %s\n' "$version"
