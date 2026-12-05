#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
[[ $# == 1 && ($1 == amd64 || $1 == arm64) ]]
arch=$1
"$BASH" tasks/deps/prepare-release "$arch"
tar -cf "payload-$arch.tar" -C bin release-payloads
