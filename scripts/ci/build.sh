#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

if [[ "$(go env GOOS)" == darwin ]]; then
	export SBXR_SKIP_DARWIN_SIGNING=1
fi
tasks/build
tasks/release-check
