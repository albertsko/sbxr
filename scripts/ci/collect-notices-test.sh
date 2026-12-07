#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
cp go.sum "$temp/go.sum"

printf 'libkrun fixture license\n' >"$temp/LICENSE"
bash scripts/ci/collect-notices.sh "$temp/notices" "$temp/LICENSE"
test -s "$temp/notices/github.com/docker/cli/NOTICE"
cmp "$temp/LICENSE" "$temp/notices/libkrun/LICENSE"
cmp go.sum "$temp/go.sum"

echo 'collect-notices-test: PASS'
