#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
[[ $# == 1 && ($1 == amd64 || $1 == arm64) ]]
arch=$1
# Release mode rejects an existing output and bypasses development caches.
mise run image:build --arch "$arch" --kernel-dir "$PWD/release-kernel" --out "$PWD/release-image" --release
tar -cf "image-$arch.tar" -C release-image "linux-$arch"
