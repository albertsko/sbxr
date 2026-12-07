#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

if [[ "$(go env GOOS)" == darwin ]]; then
	export SBXR_SKIP_DARWIN_SIGNING=1
fi
export SBXR_GUEST_ARCH
SBXR_GUEST_ARCH=$(go env GOARCH)
if [[ "$(go env GOOS)" == linux ]]; then
	scripts/ci/guest-tools-cache-test.sh
	SBXR_GUEST_TOOLS_SKIP_TESTS=0 tasks/guest/tools --arch "$SBXR_GUEST_ARCH"
fi
SBXR_SKIP_VM_PAYLOAD=1 tasks/build
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
for target in linux/amd64 linux/arm64 darwin/arm64; do
	CGO_ENABLED=0 GOOS=${target%/*} GOARCH=${target#*/} go build -o "$tmp/" ./cmd/...
done
