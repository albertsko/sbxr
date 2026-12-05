#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

if [[ "$(go env GOOS)" == darwin ]]; then
	export SBXR_SKIP_DARWIN_SIGNING=1
fi
tasks/build
tasks/release-check
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
for target in linux/amd64 linux/arm64 darwin/arm64; do
	CGO_ENABLED=0 GOOS=${target%/*} GOARCH=${target#*/} go build -o "$tmp/" ./cmd/sbxr
done
