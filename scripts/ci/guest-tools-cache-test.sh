#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
arch=$(go env GOARCH)
SBXR_GUEST_TOOLS_SKIP_TESTS=1 tasks/guest/tools --arch "$arch"
if [[ -e "bin/guest-tools/linux-$arch/inputs" ]]; then
	printf '%s\n' 'FAIL: skipped tests published a validated stamp' >&2
	exit 1
fi
printf '%s\n' 'guest-tools-cache-test: PASS'
